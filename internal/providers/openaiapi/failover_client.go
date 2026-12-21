package openaiapi

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"luckclaw/internal/config"
)

// FailoverClient wraps multiple clients and tries the next on retryable failure.
type FailoverClient struct {
	Clients []*Client
	Models  []string // Optional provider-native model IDs, parallel to Clients.
}

func NewFailoverClient(clients []*Client) *FailoverClient {
	return &FailoverClient{Clients: clients}
}

func NewModelFailoverClient(clients []*Client, models []string) *FailoverClient {
	return &FailoverClient{Clients: clients, Models: models}
}

// ConfiguredFailoverClient resolves the route from each request's canonical
// provider/model ID and caches the configured endpoint clients.
type ConfiguredFailoverClient struct {
	cfg     config.Config
	timeout time.Duration
	mu      sync.Mutex
	clients map[string]*Client
}

// NewConfiguredFailoverClient validates the initial route and creates a client
// that resolves the provider chain dynamically (for model overrides/routing).
func NewConfiguredFailoverClient(cfg config.Config, model string, timeout time.Duration) (*ConfiguredFailoverClient, error) {
	client := &ConfiguredFailoverClient{
		cfg: cfg, timeout: timeout, clients: make(map[string]*Client),
	}
	if _, err := client.chain(model); err != nil {
		return nil, err
	}
	return client, nil
}

func (f *ConfiguredFailoverClient) clientFor(p config.SelectedProvider) *Client {
	name := strings.ToLower(strings.TrimSpace(p.Name))
	f.mu.Lock()
	defer f.mu.Unlock()
	if client := f.clients[name]; client != nil {
		return client
	}
	headers := make(map[string]string, len(p.ExtraHeaders)+1)
	for key, value := range p.ExtraHeaders {
		headers[key] = value
	}
	if _, ok := headers["x-session-affinity"]; !ok {
		headers["x-session-affinity"] = "true"
	}
	client := &Client{
		APIKey:                p.APIKey,
		APIBase:               p.APIBase,
		ExtraHeaders:          headers,
		SupportsPromptCaching: config.SupportsPromptCaching(name),
		HTTPClient:            NewHTTPClientWithProxy(&f.cfg.Tools.Web, f.timeout),
	}
	f.clients[name] = client
	return client
}

func (f *ConfiguredFailoverClient) chain(model string) (*FailoverClient, error) {
	if strings.TrimSpace(model) == "" {
		model = f.cfg.Agents.Defaults.Model
	}
	candidates := f.cfg.SelectProviderCandidates(model)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("no configured provider can serve model %s", model)
	}
	clients := make([]*Client, 0, len(candidates))
	models := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		p := candidate.Provider
		if strings.TrimSpace(p.APIBase) == "" {
			if len(clients) == 0 {
				return nil, fmt.Errorf("provider %s has no apiBase", p.Name)
			}
			continue
		}
		clients = append(clients, f.clientFor(p))
		models = append(models, candidate.Model)
	}
	if len(clients) == 0 {
		return nil, fmt.Errorf("no configured provider has a usable apiBase for model %s", model)
	}
	return NewModelFailoverClient(clients, models), nil
}

func (f *ConfiguredFailoverClient) Chat(ctx context.Context, req ChatRequest) (ChatResult, error) {
	chain, err := f.chain(req.Model)
	if err != nil {
		return ChatResult{}, err
	}
	return chain.Chat(ctx, req)
}

func (f *ConfiguredFailoverClient) ChatStream(ctx context.Context, req ChatRequest, cb StreamCallbacks) (ChatResult, error) {
	chain, err := f.chain(req.Model)
	if err != nil {
		return ChatResult{}, err
	}
	return chain.ChatStream(ctx, req, cb)
}

func (f *FailoverClient) Chat(ctx context.Context, req ChatRequest) (ChatResult, error) {
	var lastErr error
	for i, c := range f.Clients {
		if c == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ChatResult{}, err
		}
		attempt := req
		if i < len(f.Models) && strings.TrimSpace(f.Models[i]) != "" {
			attempt.Model = f.Models[i]
		}
		res, err := c.Chat(ctx, attempt)
		if err == nil {
			return res, nil
		}
		lastErr = err
		fe, ok := err.(*FailoverError)
		if !ok || !fe.Fallbackable() {
			return ChatResult{}, err
		}
	}
	return ChatResult{}, lastErr
}

func (f *FailoverClient) ChatStream(ctx context.Context, req ChatRequest, cb StreamCallbacks) (ChatResult, error) {
	var lastErr error
	for i, c := range f.Clients {
		if c == nil {
			continue
		}
		if err := ctx.Err(); err != nil {
			return ChatResult{}, err
		}
		attempt := req
		if i < len(f.Models) && strings.TrimSpace(f.Models[i]) != "" {
			attempt.Model = f.Models[i]
		}
		emitted := false
		wrapped := StreamCallbacks{
			OnDelta: func(delta string) {
				if delta != "" {
					emitted = true
				}
				if cb.OnDelta != nil {
					cb.OnDelta(delta)
				}
			},
			OnToolCall: func(tc ToolCall) {
				emitted = true
				if cb.OnToolCall != nil {
					cb.OnToolCall(tc)
				}
			},
		}
		res, err := c.ChatStream(ctx, attempt, wrapped)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if emitted {
			return ChatResult{}, err
		}
		fe, ok := err.(*FailoverError)
		if !ok || !fe.Fallbackable() {
			return ChatResult{}, err
		}
	}
	return ChatResult{}, lastErr
}
