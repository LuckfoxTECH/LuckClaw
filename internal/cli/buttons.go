package cli

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"luckclaw/internal/channels"
	"luckclaw/internal/config"
	"luckclaw/internal/paths"

	"github.com/spf13/cobra"
)

func newButtonsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "buttons",
		Short: "Test the configured device GPIO buttons",
		Long:  "Read the configured voice.local.gpioPins and print debounced press/release events without recording audio or contacting a provider.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			configPath, err := paths.ConfigPath()
			if err != nil {
				return err
			}
			cfg, err := config.Load(configPath)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return channels.RunGPIOButtonDiagnostic(
				ctx,
				cfg.Voice.Local.GPIOPins,
				cfg.Voice.Local.ActiveLow,
				time.Duration(cfg.Voice.Local.DebounceMS)*time.Millisecond,
				cmd.OutOrStdout(),
			)
		},
	}
}
