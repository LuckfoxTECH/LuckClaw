package channels

import (
	"context"
	"fmt"
	"io"
	"time"
)

// RunGPIOButtonDiagnostic reads the configured button GPIOs and reports stable
// press/release transitions. It does not start recording or require audio or
// network services.
func RunGPIOButtonDiagnostic(ctx context.Context, pins []int, activeLow bool, debounce time.Duration, out io.Writer) error {
	if len(pins) == 0 {
		return fmt.Errorf("no GPIO pins configured")
	}
	if debounce < 25*time.Millisecond {
		debounce = 50 * time.Millisecond
	}

	buttons := make([]*gpioButton, 0, len(pins))
	for _, pin := range pins {
		button, err := openGPIOButton(pin, activeLow)
		if err != nil {
			for _, opened := range buttons {
				opened.close()
			}
			return fmt.Errorf("open button GPIO %d: %w", pin, err)
		}
		buttons = append(buttons, button)
	}
	defer func() {
		for _, button := range buttons {
			button.close()
		}
	}()

	_, _ = fmt.Fprintf(out, "Button test ready (activeLow=%t, debounce=%s). Press and release each button; Ctrl+C exits.\n", activeLow, debounce)
	for i, button := range buttons {
		pressed, err := button.pressed()
		if err != nil {
			return fmt.Errorf("read button %d GPIO %d: %w", i+1, button.number, err)
		}
		state := "released"
		if pressed {
			state = "PRESSED"
		}
		_, _ = fmt.Fprintf(out, "Button %d (GPIO %d): %s\n", i+1, button.number, state)
	}

	const pollInterval = 25 * time.Millisecond
	stable := make([]bool, len(buttons))
	candidate := make([]bool, len(buttons))
	changedAt := make([]time.Time, len(buttons))
	initialized := make([]bool, len(buttons))
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			for i, button := range buttons {
				pressed, err := button.pressed()
				if err != nil {
					_, _ = fmt.Fprintf(out, "Read error for button %d (GPIO %d): %v\n", i+1, button.number, err)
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
				state := "RELEASED"
				if pressed {
					state = "PRESSED"
				}
				_, _ = fmt.Fprintf(out, "Button %d (GPIO %d): %s\n", i+1, button.number, state)
			}
		}
	}
}
