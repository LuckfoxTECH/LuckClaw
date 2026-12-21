package cli

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"luckclaw/internal/agent"
	"luckclaw/internal/config"
	"luckclaw/internal/paths"
	"luckclaw/internal/providers/openaiapi"
	"luckclaw/internal/providers/transcription"
	sessionpkg "luckclaw/internal/session"

	"github.com/spf13/cobra"
)

func newVoiceCmd() *cobra.Command {
	var duration int
	var session string
	var noTTS bool

	cmd := &cobra.Command{
		Use:   "voice",
		Short: "Run one push-to-talk voice conversation",
		Long:  "Record a short clip with arecord, transcribe it with Groq, ask LuckClaw, then speak the answer with Edge TTS.",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath, err := paths.ConfigPath()
			if err != nil {
				return err
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			voice := cfg.Voice
			if cmd.Flags().Changed("duration") && duration < 1 {
				return exitf(cmd, "Recording duration must be between 1 and 120 seconds")
			}
			if duration <= 0 {
				duration = voice.DurationSeconds
			}
			if duration <= 0 {
				duration = 5
			}
			if duration > 120 {
				return exitf(cmd, "Recording duration must be between 1 and 120 seconds")
			}
			if strings.TrimSpace(session) == "" {
				session = "voice:default"
			}
			requiredCommands := []string{voice.CaptureCommand}
			if !noTTS {
				requiredCommands = append(requiredCommands, voice.PlaybackCommand, voice.DecoderCommand, voice.EdgeTTSCommand)
			}
			for _, command := range requiredCommands {
				if _, err := exec.LookPath(command); err != nil {
					return fmt.Errorf("required voice command %q was not found in PATH: %w", command, err)
				}
			}
			apiKey := strings.TrimSpace(cfg.Providers.Groq.APIKey)
			if apiKey == "" {
				apiKey = strings.TrimSpace(os.Getenv("GROQ_API_KEY"))
			}
			if apiKey == "" {
				return exitf(cmd, "Groq API key is required: configure providers.groq.apiKey or GROQ_API_KEY")
			}

			tmpDir, err := os.MkdirTemp("", "luckclaw-voice-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmpDir)
			inputPath := filepath.Join(tmpDir, "input.wav")
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Recording %d seconds from %s...\n", duration, voice.CaptureDevice)
			captureArgs := []string{
				"-D", voice.CaptureDevice,
				"-f", voice.SampleFormat,
				"-r", fmt.Sprint(voice.SampleRate),
				"-c", fmt.Sprint(voice.Channels),
				"-d", fmt.Sprint(duration),
				inputPath,
			}
			if output, err := exec.CommandContext(cmd.Context(), voice.CaptureCommand, captureArgs...).CombinedOutput(); err != nil {
				return fmt.Errorf("recording failed (%s): %w: %s", voice.CaptureCommand, err, strings.TrimSpace(string(output)))
			}

			transcriber := &transcription.GroqTranscription{
				APIKey: apiKey,
				Model:  voice.GroqModel,
				HTTP:   openaiapi.NewHTTPClientWithProxy(&cfg.Tools.Web, 90*time.Second),
			}
			transcript, err := transcriber.Transcribe(inputPath)
			if err != nil {
				return fmt.Errorf("Groq STT failed: %w", err)
			}
			transcript = strings.TrimSpace(transcript)
			if transcript == "" {
				return fmt.Errorf("Groq STT returned an empty transcript")
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "You: %s\n", transcript)

			model := cfg.Agents.Defaults.Model
			client, err := openaiapi.NewConfiguredFailoverClient(cfg, model, 120*time.Second)
			if err != nil {
				return err
			}
			sessions := sessionpkg.NewManager()
			if ws, expandErr := paths.ExpandUser(cfg.Agents.Defaults.Workspace); expandErr == nil && ws != "" {
				sessions.Workspace = ws
			}
			loop := agent.New(cfg, client, sessions, model, nil)
			answer, err := loop.ProcessDirect(cmd.Context(), transcript, session)
			if err != nil {
				return err
			}
			answer = strings.TrimSpace(answer)
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "LuckClaw: %s\n", answer)
			if noTTS || answer == "" {
				return nil
			}

			mp3Path := filepath.Join(tmpDir, "answer.mp3")
			wavPath := filepath.Join(tmpDir, "answer.wav")
			ttsArgs := voice.EdgeTTSArgs(answer, mp3Path)
			if output, err := exec.CommandContext(cmd.Context(), voice.EdgeTTSCommand, ttsArgs...).CombinedOutput(); err != nil {
				return fmt.Errorf("Edge TTS failed (%s): %w: %s", voice.EdgeTTSCommand, err, strings.TrimSpace(string(output)))
			}
			decodeArgs := []string{
				"-y", "-loglevel", "error", "-i", mp3Path,
				"-ar", fmt.Sprint(voice.SampleRate), "-ac", fmt.Sprint(voice.Channels),
				"-c:a", "pcm_s32le", "-f", "wav", wavPath,
			}
			if output, err := exec.CommandContext(cmd.Context(), voice.DecoderCommand, decodeArgs...).CombinedOutput(); err != nil {
				return fmt.Errorf("audio decode failed (%s): %w: %s", voice.DecoderCommand, err, strings.TrimSpace(string(output)))
			}
			playArgs := []string{"-D", voice.PlaybackDevice, wavPath}
			if output, err := exec.CommandContext(cmd.Context(), voice.PlaybackCommand, playArgs...).CombinedOutput(); err != nil {
				return fmt.Errorf("playback failed (%s): %w: %s", voice.PlaybackCommand, err, strings.TrimSpace(string(output)))
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&duration, "duration", 0, "Recording duration in seconds (default from voice config)")
	cmd.Flags().StringVar(&session, "session", "voice:default", "Session ID for conversation memory")
	cmd.Flags().BoolVar(&noTTS, "no-tts", false, "Print the response without speaking it")
	return cmd
}
