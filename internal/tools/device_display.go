package tools

import (
	"context"
	"fmt"
	"strings"
)

// OLEDDisplay is implemented by the local device channel when its OLED is enabled.
type OLEDDisplay interface {
	Show(ctx context.Context, title, body string) error
}

type OLEDDisplayWithHold interface {
	ShowFor(ctx context.Context, title, body string, holdSeconds int) error
}

// DeviceDisplayTool lets the agent show a short status or result on the device OLED.
type DeviceDisplayTool struct {
	Display OLEDDisplay
}

func (t *DeviceDisplayTool) Name() string { return "device_display" }

func (t *DeviceDisplayTool) Description() string {
	return "Show a short title and message on the Luckfox device's 128x64 OLED. Use for concise status, reminders, or results; the display is shared with the local voice mode."
}

func (t *DeviceDisplayTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string", "description": "Short OLED heading."},
			"text":  map[string]any{"type": "string", "description": "Short message to show below the heading."},
		},
		"required": []string{"title", "text"},
	}
}

func (t *DeviceDisplayTool) Execute(ctx context.Context, args map[string]any) (string, error) {
	if t.Display == nil {
		return "", fmt.Errorf("device OLED is unavailable")
	}
	title, _ := args["title"].(string)
	body, _ := args["text"].(string)
	title, body = strings.TrimSpace(title), strings.TrimSpace(body)
	if title == "" || body == "" {
		return "", fmt.Errorf("title and text are required")
	}
	titleRunes := []rune(title)
	if len(titleRunes) > 80 {
		title = string(titleRunes[:80])
	}
	bodyRunes := []rune(body)
	if len(bodyRunes) > 300 {
		body = string(bodyRunes[:300])
	}
	var err error
	if display, ok := t.Display.(OLEDDisplayWithHold); ok {
		err = display.ShowFor(ctx, title, body, 10)
	} else {
		err = t.Display.Show(ctx, title, body)
	}
	if err != nil {
		return "", err
	}
	return "OLED updated and held for 10 seconds", nil
}
