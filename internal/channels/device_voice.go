package channels

import (
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"luckclaw/internal/bus"
	"luckclaw/internal/config"
	"luckclaw/internal/providers/openaiapi"
	"luckclaw/internal/providers/transcription"
)

//go:embed oled_display.py
var oledDisplayScript string

type gpioButton struct {
	number int
	dir    string
	owned  bool
}

func openGPIOButton(number int, activeLow bool) (*gpioButton, error) {
	dir := filepath.Join("/sys/class/gpio", "gpio"+strconv.Itoa(number))
	owned := false
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		exportErr := os.WriteFile("/sys/class/gpio/export", []byte(strconv.Itoa(number)), 0)
		if exportErr != nil && !errors.Is(exportErr, syscall.EBUSY) {
			return nil, fmt.Errorf("export GPIO %d: %w", number, exportErr)
		}
		owned = exportErr == nil
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(dir); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("GPIO %d did not appear under /sys/class/gpio: %w", number, err)
	}
	b := &gpioButton{number: number, dir: dir, owned: owned}
	settings := []struct{ name, value string }{
		{name: "direction", value: "in"},
		{name: "active_low", value: boolDigit(activeLow)},
		{name: "edge", value: "both"},
	}
	for _, setting := range settings {
		if err := os.WriteFile(filepath.Join(dir, setting.name), []byte(setting.value), 0); err != nil {
			b.close()
			return nil, fmt.Errorf("configure GPIO %d %s (check pin mux and permissions): %w", number, setting.name, err)
		}
	}
	return b, nil
}

func boolDigit(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (b *gpioButton) pressed() (bool, error) {
	data, err := os.ReadFile(filepath.Join(b.dir, "value"))
	if err != nil {
		return false, err
	}
	value := strings.TrimSpace(string(data))
	if value != "0" && value != "1" {
		return false, fmt.Errorf("GPIO %d returned unexpected value %q", b.number, value)
	}
	return value == "1", nil // active_low is configured through sysfs
}

func (b *gpioButton) close() {
	if b.owned {
		_ = os.WriteFile("/sys/class/gpio/unexport", []byte(strconv.Itoa(b.number)), 0)
	}
}

type captureResult struct {
	path          string
	err           error
	stopRequested bool
}

type deviceVoiceChannel struct {
	cfg         config.Config
	bus         *bus.MessageBus
	transcriber interface {
		TranscribeContext(context.Context, string) (string, error)
	}
	tmpDir string

	mu             sync.Mutex
	displayMu      sync.Mutex
	displayCmd     *exec.Cmd
	displayInput   io.WriteCloser
	speakMu        sync.Mutex
	inFlight       bool
	discardCapture bool
	lastAnswer     string
	volume         float64
	playbackCancel context.CancelFunc
	recording      *exec.Cmd
	recordingDone  chan struct{}
	stopRequested  bool
	captureDone    chan captureResult
	captureWG      sync.WaitGroup
	processingWG   sync.WaitGroup
}

func NewDeviceVoiceChannel(cfg config.Config, b *bus.MessageBus) *deviceVoiceChannel {
	key := strings.TrimSpace(cfg.Providers.Groq.APIKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("GROQ_API_KEY"))
	}
	client := openaiapi.NewHTTPClientWithProxy(&cfg.Tools.Web, 90*time.Second)
	tmpDir, _ := os.MkdirTemp("", "luckclaw-device-voice-")
	return &deviceVoiceChannel{
		cfg:         cfg,
		bus:         b,
		transcriber: &transcription.GroqTranscription{APIKey: key, Model: cfg.Voice.GroqModel, HTTP: client},
		tmpDir:      tmpDir,
		volume:      1.0,
		captureDone: make(chan captureResult, 1),
	}
}

func (c *deviceVoiceChannel) Name() string { return "device_voice" }

func (c *deviceVoiceChannel) Show(ctx context.Context, title, body string) error {
	return c.ShowFor(ctx, title, body, 10)
}

// ShowFor renders a message and resets the OLED's idle-clear timeout.
func (c *deviceVoiceChannel) ShowFor(ctx context.Context, title, body string, holdSeconds int) error {
	oled := c.cfg.Voice.Local.OLED
	if !oled.Enabled {
		return nil
	}
	c.displayMu.Lock()
	defer c.displayMu.Unlock()
	if c.displayInput == nil {
		args := []string{"-u", "-c", oledDisplayScript, strconv.Itoa(oled.I2CBus), strconv.Itoa(oled.Address), oled.Driver}
		command := exec.CommandContext(ctx, oled.PythonCommand, args...)
		input, err := command.StdinPipe()
		if err != nil {
			return fmt.Errorf("OLED input pipe: %w", err)
		}
		command.Stderr = log.Writer()
		if err := command.Start(); err != nil {
			_ = input.Close()
			return fmt.Errorf("start OLED worker: %w", err)
		}
		c.displayCmd, c.displayInput = command, input
		go func() {
			err := command.Wait()
			c.displayMu.Lock()
			if c.displayCmd == command {
				c.displayCmd, c.displayInput = nil, nil
			}
			c.displayMu.Unlock()
			if err != nil && ctx.Err() == nil {
				log.Printf("[device_voice] OLED worker stopped: %v", err)
			}
		}()
	}
	message := struct {
		Title       string `json:"title"`
		Text        string `json:"text"`
		HoldSeconds int    `json:"holdSeconds"`
	}{Title: title, Text: body, HoldSeconds: holdSeconds}
	if err := json.NewEncoder(c.displayInput).Encode(message); err != nil {
		_ = c.displayInput.Close()
		c.displayInput = nil
		return fmt.Errorf("OLED update failed: %w", err)
	}
	return nil
}

func (c *deviceVoiceChannel) Start(ctx context.Context) error {
	local := c.cfg.Voice.Local
	if !local.Enabled {
		return nil
	}
	defer func() {
		c.stopCapture()
		done := make(chan struct{})
		go func() { c.captureWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			c.mu.Lock()
			if c.recording != nil && c.recording.Process != nil {
				_ = c.recording.Process.Kill()
			}
			c.mu.Unlock()
			<-done
		}
		c.processingWG.Wait()
		c.cancelPlayback()
		c.closeDisplayWorker()
		if c.tmpDir != "" {
			_ = os.RemoveAll(c.tmpDir)
		}
	}()
	if c.tmpDir == "" {
		return fmt.Errorf("could not create temporary directory for local voice")
	}
	if local.OLED.Enabled {
		if _, err := exec.LookPath(local.OLED.PythonCommand); err != nil {
			log.Printf("[device_voice] OLED disabled for this run: %v", err)
		} else if err := c.Show(ctx, "LuckClaw", "Starting device..."); err != nil {
			log.Printf("[device_voice] OLED unavailable for this run: %v", err)
		}
	}
	buttons := make([]*gpioButton, 0, len(local.GPIOPins))
	for _, number := range local.GPIOPins {
		button, err := openGPIOButton(number, local.ActiveLow)
		if err != nil {
			for _, opened := range buttons {
				opened.close()
			}
			return err
		}
		buttons = append(buttons, button)
	}
	defer func() {
		for _, button := range buttons {
			button.close()
		}
	}()
	if len(buttons) == 0 {
		return fmt.Errorf("voice.local.gpioPins must contain at least one GPIO")
	}
	_ = c.Show(ctx, "LuckClaw", "Press BTN1 to talk")
	debounce := time.Duration(local.DebounceMS) * time.Millisecond
	if debounce < 25*time.Millisecond {
		debounce = 25 * time.Millisecond
	}
	interval := 25 * time.Millisecond
	stable := make([]bool, len(buttons))
	candidate := make([]bool, len(buttons))
	changedAt := make([]time.Time, len(buttons))
	initialized := make([]bool, len(buttons))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			c.stopCapture()
			return nil
		case capture := <-c.captureDone:
			c.processingWG.Add(1)
			go func() {
				defer c.processingWG.Done()
				c.finishCapture(ctx, capture)
			}()
		case now := <-ticker.C:
			for i, button := range buttons {
				pressed, err := button.pressed()
				if err != nil {
					log.Printf("[device_voice] read GPIO %d: %v", button.number, err)
					continue
				}
				if !initialized[i] {
					initialized[i], stable[i], candidate[i] = true, pressed, pressed
					changedAt[i] = now
					continue
				}
				if pressed != candidate[i] {
					candidate[i], changedAt[i] = pressed, now
					continue
				}
				if pressed == stable[i] || now.Sub(changedAt[i]) < debounce {
					continue
				}
				stable[i] = pressed
				state := "released"
				if pressed {
					state = "pressed"
				}
				log.Printf("[device_voice] button %d GPIO %d %s", i+1, button.number, state)
				c.onButton(ctx, i, pressed)
			}
		}
	}
}

func (c *deviceVoiceChannel) closeDisplayWorker() {
	c.displayMu.Lock()
	input := c.displayInput
	c.displayInput = nil
	c.displayMu.Unlock()
	if input != nil {
		_ = input.Close()
	}
}

func (c *deviceVoiceChannel) Stop(ctx context.Context) error {
	c.cancelPlayback()
	c.stopCapture()
	return nil
}

func (c *deviceVoiceChannel) onButton(ctx context.Context, index int, pressed bool) {
	if index == 0 {
		if !pressed {
			return
		}
		c.mu.Lock()
		recording := c.recording != nil
		c.mu.Unlock()
		if recording {
			_ = c.Show(ctx, "Stopping...", "Sending to Groq")
			c.stopCapture()
		} else {
			c.startCapture(ctx)
		}
		return
	}
	if !pressed {
		return
	}
	switch index {
	case 1: // Stop current recording or playback.
		c.mu.Lock()
		recording := c.recording != nil
		if recording {
			c.discardCapture = true
		}
		c.mu.Unlock()
		c.stopCapture()
		c.cancelPlayback()
		if !recording {
			_ = c.Show(ctx, "LuckClaw", "Playback stopped")
		}
	case 2: // Repeat last spoken answer.
		c.mu.Lock()
		answer := c.lastAnswer
		c.mu.Unlock()
		if answer != "" {
			go c.speak(ctx, answer)
		}
	case 3:
		c.adjustVolume(ctx, -0.1)
	case 4:
		c.adjustVolume(ctx, 0.1)
	default:
		log.Printf("[device_voice] button %d has no action", index+1)
	}
}

func (c *deviceVoiceChannel) startCapture(ctx context.Context) {
	c.mu.Lock()
	if c.inFlight || c.recording != nil {
		c.mu.Unlock()
		_ = c.Show(ctx, "LuckClaw", "Busy - wait")
		return
	}
	c.inFlight = true
	c.mu.Unlock()
	c.cancelPlayback()
	path := filepath.Join(c.tmpDir, "input.wav")
	voice := c.cfg.Voice
	args := []string{"-D", voice.CaptureDevice, "-f", voice.SampleFormat, "-r", strconv.Itoa(voice.SampleRate), "-c", strconv.Itoa(voice.Channels), "-d", strconv.Itoa(c.cfg.Voice.Local.MaxRecordingSeconds), "-t", "wav", path}
	command := exec.CommandContext(ctx, voice.CaptureCommand, args...)
	done := make(chan struct{})
	output, err := os.Create(filepath.Join(c.tmpDir, "arecord.log"))
	if err == nil {
		command.Stderr = output
	}
	if err := command.Start(); err != nil {
		if output != nil {
			_ = output.Close()
		}
		c.mu.Lock()
		c.inFlight = false
		c.mu.Unlock()
		log.Printf("[device_voice] start capture: %v", err)
		_ = c.Show(ctx, "Voice error", "arecord failed")
		return
	}
	if output != nil {
		_ = output.Close()
	}
	c.mu.Lock()
	c.recording = command
	c.recordingDone = done
	c.stopRequested = false
	c.captureWG.Add(1)
	c.mu.Unlock()
	_ = c.Show(ctx, "Listening...", "Press BTN1 again to send")
	go func() {
		defer c.captureWG.Done()
		err := command.Wait()
		close(done)
		c.mu.Lock()
		stopRequested := c.stopRequested
		if c.recording == command {
			c.recording = nil
			c.recordingDone = nil
			c.stopRequested = false
		}
		c.mu.Unlock()
		c.captureDone <- captureResult{path: path, err: err, stopRequested: stopRequested}
	}()
}

func (c *deviceVoiceChannel) stopCapture() {
	c.mu.Lock()
	command := c.recording
	done := c.recordingDone
	if command != nil {
		c.stopRequested = true
	}
	c.mu.Unlock()
	if command != nil && command.Process != nil {
		if err := command.Process.Signal(os.Interrupt); err != nil {
			log.Printf("[device_voice] signal arecord to stop: %v", err)
			return
		}
		// arecord should finalize the WAV on SIGINT. Some board images or ALSA
		// wrappers do not exit promptly, so escalate instead of uploading the
		// full maxRecordingSeconds clip after a stop-button press.
		go func(process *os.Process, finished <-chan struct{}) {
			timer := time.NewTimer(1500 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-finished:
				return
			case <-timer.C:
			}
			select {
			case <-finished:
				return
			default:
			}
			log.Printf("[device_voice] arecord did not stop on SIGINT; sending SIGTERM")
			_ = process.Signal(syscall.SIGTERM)
			timer.Reset(1000 * time.Millisecond)
			select {
			case <-finished:
				return
			case <-timer.C:
			}
			select {
			case <-finished:
				return
			default:
			}
			log.Printf("[device_voice] arecord did not stop on SIGTERM; killing process")
			_ = process.Kill()
		}(command.Process, done)
	}
}

func (c *deviceVoiceChannel) finishCapture(ctx context.Context, result captureResult) {
	c.mu.Lock()
	discard := c.discardCapture
	c.discardCapture = false
	c.mu.Unlock()
	if discard {
		_ = c.Show(ctx, "LuckClaw", "Recording discarded")
		c.setIdle()
		return
	}
	if result.err != nil {
		if !result.stopRequested || !isFinalizedWAV(result.path) {
			stderr, _ := os.ReadFile(filepath.Join(c.tmpDir, "arecord.log"))
			log.Printf("[device_voice] capture ended: %v: %s", result.err, strings.TrimSpace(string(stderr)))
			_ = c.Show(ctx, "Voice error", "Recording failed")
			c.setIdle()
			return
		}
		log.Printf("[device_voice] arecord returned %v after stop; finalized WAV will be transcribed", result.err)
	}
	info, err := os.Stat(result.path)
	if err != nil || info.Size() < 64 {
		_ = c.Show(ctx, "Voice error", "No audio captured")
		c.setIdle()
		return
	}
	_ = c.Show(ctx, "Transcribing...", "Groq STT")
	transcript, err := c.transcriber.TranscribeContext(ctx, result.path)
	if err != nil {
		log.Printf("[device_voice] Groq STT failed: %v", err)
		_ = c.Show(ctx, "Voice error", "Groq STT failed")
		c.setIdle()
		return
	}
	transcript = strings.TrimSpace(transcript)
	if transcript == "" {
		_ = c.Show(ctx, "Voice error", "No speech detected")
		c.setIdle()
		return
	}
	_ = c.Show(ctx, "You said:", transcript)
	if err := c.bus.PublishInbound(ctx, bus.InboundMessage{
		Channel:  c.Name(),
		SenderID: "local",
		ChatID:   c.cfg.Voice.Local.SessionID,
		Content:  transcript,
		Metadata: map[string]any{"input": "voice", "transcript": transcript},
	}); err != nil {
		log.Printf("[device_voice] publish inbound failed: %v", err)
		c.setIdle()
	}
}

func isFinalizedWAV(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() < 44 {
		return false
	}
	header := make([]byte, 44)
	if _, err := io.ReadFull(file, header); err != nil {
		return false
	}
	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" || string(header[36:40]) != "data" {
		return false
	}
	dataSize := int64(binary.LittleEndian.Uint32(header[40:44]))
	return dataSize > 0 && dataSize+44 <= info.Size()
}

func (c *deviceVoiceChannel) Send(ctx context.Context, msg bus.OutboundMessage) error {
	if msg.ChatID != c.cfg.Voice.Local.SessionID {
		return nil
	}
	if msg.Type == bus.MsgToolProgress {
		return c.Show(ctx, "Thinking...", msg.Content)
	}
	answer := strings.TrimSpace(msg.Content)
	if answer == "" {
		c.setIdle()
		return nil
	}
	c.mu.Lock()
	c.lastAnswer = answer
	c.mu.Unlock()
	_ = c.Show(ctx, "LuckClaw:", answer)
	err := c.speak(ctx, answer)
	c.setIdle()
	return err
}

func (c *deviceVoiceChannel) speak(parent context.Context, answer string) error {
	c.speakMu.Lock()
	defer c.speakMu.Unlock()
	voice := c.cfg.Voice
	mp3Path := filepath.Join(c.tmpDir, "answer.mp3")
	wavPath := filepath.Join(c.tmpDir, "answer.wav")
	ctx, cancel := context.WithCancel(parent)
	c.mu.Lock()
	if c.playbackCancel != nil {
		c.playbackCancel()
	}
	c.playbackCancel = cancel
	volume := c.volume
	c.mu.Unlock()
	defer func() {
		cancel()
		c.mu.Lock()
		if c.playbackCancel != nil {
			c.playbackCancel = nil
		}
		c.mu.Unlock()
	}()
	ttsArgs := voice.EdgeTTSArgs(answer, mp3Path)
	if output, err := exec.CommandContext(ctx, voice.EdgeTTSCommand, ttsArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("Edge TTS failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	decodeArgs := []string{"-y", "-loglevel", "error", "-i", mp3Path, "-af", fmt.Sprintf("volume=%.2f", volume), "-ar", strconv.Itoa(voice.SampleRate), "-ac", strconv.Itoa(voice.Channels), "-c:a", "pcm_s32le", "-f", "wav", wavPath}
	if output, err := exec.CommandContext(ctx, voice.DecoderCommand, decodeArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("audio decode failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	if output, err := exec.CommandContext(ctx, voice.PlaybackCommand, "-D", voice.PlaybackDevice, wavPath).CombinedOutput(); err != nil {
		return fmt.Errorf("audio playback failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

func (c *deviceVoiceChannel) adjustVolume(ctx context.Context, delta float64) {
	c.mu.Lock()
	c.volume += delta
	if c.volume < 0.2 {
		c.volume = 0.2
	}
	if c.volume > 2.0 {
		c.volume = 2.0
	}
	volume := int(c.volume * 100)
	c.mu.Unlock()
	_ = c.Show(ctx, "Volume", strconv.Itoa(volume)+"%")
}

func (c *deviceVoiceChannel) cancelPlayback() {
	c.mu.Lock()
	cancel := c.playbackCancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *deviceVoiceChannel) setIdle() {
	c.mu.Lock()
	c.inFlight = false
	c.mu.Unlock()
}
