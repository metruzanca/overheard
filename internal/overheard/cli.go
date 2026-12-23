package overheard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

const version = "0.8.1"

type cliOptions struct {
	sessionsDir string
	modelsDir   string
	hidden      bool
}

// Main runs the command line interface. With no subcommand it opens the
// desktop window.
func Main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := &cliOptions{
		sessionsDir: DefaultSessionsDir(),
		modelsDir:   DefaultModelsDir(),
	}
	root := newRootCommand(opts)
	root.SetContext(ctx)
	if err := root.Execute(); err != nil {
		if errors.Is(err, errInterrupted) {
			os.Exit(130)
		}
		os.Exit(1)
	}
}

func newRootCommand(opts *cliOptions) *cobra.Command {
	root := &cobra.Command{
		Use:   "overheard",
		Short: "Record meetings and transcribe them locally",
		Long: `Record meetings and transcribe them locally.

The Flatpak exports this command as io.github.metruzanca.Overheard. Symlink
that wrapper to a shorter name for convenience:

  ln -sf "$(command -v io.github.metruzanca.Overheard)" ~/.local/bin/overheard`,
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			RunGUI(opts.sessionsDir, opts.modelsDir, opts.hidden)
			return nil
		},
	}
	root.PersistentFlags().StringVar(&opts.sessionsDir, "sessions-dir", opts.sessionsDir, "directory that holds recorded sessions")
	root.PersistentFlags().StringVar(&opts.modelsDir, "models-dir", opts.modelsDir, "directory that holds speech models")
	root.Flags().BoolVar(&opts.hidden, "hidden", false, "start in the tray without opening the window")
	_ = root.Flags().MarkHidden("hidden")

	root.AddCommand(
		newListCommand(opts),
		newShowCommand(opts),
		newPathCommand(opts),
		newRecordCommand(opts),
		newTranscribeCommand(opts),
		newSummarizeCommand(opts),
		newTemplatesCommand(opts),
		newModelsCommand(opts),
		newGUICommand(opts),
		newVersionCommand(),
		newExecLimitedCommand(),
	)
	return root
}

// newExecLimitedCommand is the private helper the decoder wrapper invokes. It
// sets rlimits and execs the real program, keeping the same PID.
func newExecLimitedCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "__exec-limited <bytes> <program> [args...]",
		Hidden:             true,
		DisableFlagParsing: true,
		Args:               cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			limit, err := strconv.ParseUint(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("invalid memory limit: %w", err)
			}
			return execLimited(args[1], args[2:], limit)
		},
	}
}

func newListCommand(opts *cliOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List recorded sessions",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			summaries, err := loadSessions(opts.sessionsDir)
			if err != nil {
				return err
			}
			if asJSON {
				return writeJSON(cmd, summaries)
			}
			return writeSessionTable(cmd, summaries)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print machine-readable JSON")
	return cmd
}

func newShowCommand(opts *cliOptions) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <session>",
		Short: "Show a session and its transcript",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := resolveSessionDir(opts.sessionsDir, args[0])
			if err != nil {
				return err
			}
			s, err := openSession(dir)
			if err != nil {
				return err
			}

			var transcript *transcriptFile
			if t, err := readTranscript(filepath.Join(dir, "transcript.json")); err == nil {
				transcript = &t
			}
			var summary *summaryFile
			if sf, err := readSummary(dir); err == nil {
				summary = &sf
			}
			if asJSON {
				return writeJSON(cmd, struct {
					Session    sessionManifest `json:"session"`
					Transcript *transcriptFile `json:"transcript,omitempty"`
					Summary    *summaryFile    `json:"summary,omitempty"`
				}{Session: s.Manifest, Transcript: transcript, Summary: summary})
			}
			return writeSessionDetail(cmd, dir, s.Manifest, transcript, summary)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print machine-readable JSON")
	return cmd
}

func newPathCommand(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "path <session>",
		Short: "Print the directory of a session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := resolveSessionDir(opts.sessionsDir, args[0])
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), dir)
			return nil
		},
	}
}

func newRecordCommand(opts *cliOptions) *cobra.Command {
	var model, language, template string
	var diarize, noDiarize, noSummary bool
	cmd := &cobra.Command{
		Use:   "record",
		Short: "Record and transcribe without opening the window",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			duration, err := cmd.Flags().GetDuration("duration")
			if err != nil {
				return err
			}
			if diarize && noDiarize {
				return fmt.Errorf("--diarize and --no-diarize cannot be used together")
			}
			if noSummary && template != "" {
				return fmt.Errorf("--template and --no-summary cannot be used together")
			}
			app := NewWithContext(cmd.Context(), opts.sessionsDir, opts.modelsDir)
			if err := app.applyModelFlags(model, language); err != nil {
				return err
			}
			if diarize || noDiarize {
				if err := app.applyDiarizeFlag(diarize); err != nil {
					return err
				}
			}
			if noSummary {
				app.applySummaryTemplateFlag("")
			} else if template != "" {
				if err := app.applySummaryTemplateFlag(template); err != nil {
					return err
				}
			}
			return app.Record(duration)
		},
	}
	cmd.Flags().Duration("duration", 30*time.Second, "how long to record")
	cmd.Flags().StringVar(&model, "model", "", "speech model id (see `overheard models`)")
	cmd.Flags().StringVar(&language, "language", "", "language code for multilingual models, empty for auto")
	cmd.Flags().BoolVar(&diarize, "diarize", false, "identify speakers, overriding the saved setting")
	cmd.Flags().BoolVar(&noDiarize, "no-diarize", false, "skip speaker identification, overriding the saved setting")
	cmd.Flags().StringVar(&template, "template", "", "summary template to apply after recording (see `overheard templates`)")
	cmd.Flags().BoolVar(&noSummary, "no-summary", false, "skip the saved summary template for this recording")
	return cmd
}

func newTranscribeCommand(opts *cliOptions) *cobra.Command {
	var model, language string
	var diarize, noDiarize bool
	cmd := &cobra.Command{
		Use:   "transcribe <session>",
		Short: "Run transcription again for a session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := resolveSessionDir(opts.sessionsDir, args[0])
			if err != nil {
				return err
			}
			if diarize && noDiarize {
				return fmt.Errorf("--diarize and --no-diarize cannot be used together")
			}
			app := NewWithContext(cmd.Context(), opts.sessionsDir, opts.modelsDir)
			if err := app.applyModelFlags(model, language); err != nil {
				return err
			}
			if diarize || noDiarize {
				if err := app.applyDiarizeFlag(diarize); err != nil {
					return err
				}
			}
			return app.Transcribe(dir)
		},
	}
	cmd.Flags().StringVar(&model, "model", "", "speech model id (see `overheard models`)")
	cmd.Flags().StringVar(&language, "language", "", "language code for multilingual models, empty for auto")
	cmd.Flags().BoolVar(&diarize, "diarize", false, "identify speakers, overriding the saved setting")
	cmd.Flags().BoolVar(&noDiarize, "no-diarize", false, "skip speaker identification, overriding the saved setting")
	return cmd
}

func newSummarizeCommand(opts *cliOptions) *cobra.Command {
	var template, baseURL, model string
	cmd := &cobra.Command{
		Use:   "summarize <session>",
		Short: "Create or replace a meeting summary",
		Long: `Create or replace a meeting summary with an OpenAI-compatible endpoint.

The endpoint, model and key normally come from Settings. Use the flags or
OVERHEARD_SUMMARY_BASE_URL, OVERHEARD_SUMMARY_MODEL and
OVERHEARD_SUMMARY_API_KEY to override them for one run.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, err := resolveSessionDir(opts.sessionsDir, args[0])
			if err != nil {
				return err
			}
			app := NewWithContext(cmd.Context(), opts.sessionsDir, opts.modelsDir)
			if err := app.applySummaryEndpointFlags(baseURL, model); err != nil {
				return err
			}
			if err := app.RunSummary(dir, template); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), filepath.Join(dir, "summary.md"))
			return nil
		},
	}
	cmd.Flags().StringVar(&template, "template", "", "summary template id (see `overheard templates`)")
	cmd.Flags().StringVar(&baseURL, "summary-base-url", "", "OpenAI-compatible base URL, overriding the saved setting")
	cmd.Flags().StringVar(&model, "summary-model", "", "chat model name, overriding the saved setting")
	return cmd
}

func newTemplatesCommand(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "templates",
		Aliases: []string{"summary-templates"},
		Short:   "List summary templates",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tKIND\tDESCRIPTION")
			for _, t := range summaryTemplates(loadSettings()) {
				kind := "built-in"
				if !t.Builtin {
					kind = "custom"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", t.ID, t.Name, kind, t.Description)
			}
			return w.Flush()
		},
	}
}

func newModelsCommand(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "models",
		Short: "List available speech models",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tLANGUAGES\tSIZE\tINSTALLED")
			for _, m := range modelCatalog {
				installed := "no"
				if m.ready(m.dir(opts.modelsDir)) {
					installed = "yes"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.ID, m.Languages, modelSizeLabel(m.Size), installed)
			}
			if speakerIdentificationEnabled {
				installed := "no"
				if speakerDiarization.ready(opts.modelsDir) {
					installed = "yes"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", "speaker-diarization", "any", modelSizeLabel(speakerDiarization.size()), installed)
			}
			return w.Flush()
		},
	}
}

func newGUICommand(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:     "gui",
		Aliases: []string{"open"},
		Short:   "Open the desktop window",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			RunGUI(opts.sessionsDir, opts.modelsDir, false)
			return nil
		},
	}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintln(cmd.OutOrStdout(), "overheard "+version)
		},
	}
}

// resolveSessionDir accepts either a session ID or a directory path.
func resolveSessionDir(root, arg string) (string, error) {
	if arg == "" {
		return "", errors.New("session is required")
	}
	if filepath.IsAbs(arg) || strings.ContainsRune(arg, os.PathSeparator) {
		info, err := os.Stat(arg)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("session %q not found", arg)
		}
		return filepath.Abs(arg)
	}
	dir := filepath.Join(root, arg)
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("session %q not found in %s", arg, root)
	}
	return dir, nil
}

func writeJSON(cmd *cobra.Command, v any) error {
	enc := json.NewEncoder(cmd.OutOrStdout())
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeSessionTable(cmd *cobra.Command, sessions []sessionSummary) error {
	out := cmd.OutOrStdout()
	if len(sessions) == 0 {
		fmt.Fprintln(out, "No sessions.")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTARTED\tDURATION\tSTATUS\tSNIPPET")
	for _, s := range sessions {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			s.ID,
			s.StartedAt.Local().Format("2006-01-02 15:04"),
			formatClock(s.DurationMs),
			s.Status,
			truncate(s.Snippet, 60),
		)
	}
	return w.Flush()
}

func writeSessionDetail(cmd *cobra.Command, dir string, m sessionManifest, t *transcriptFile, summary *summaryFile) error {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Session:  %s\n", m.ID)
	if m.Name != "" {
		fmt.Fprintf(out, "Name:     %s\n", m.Name)
	}
	fmt.Fprintf(out, "Started:  %s\n", m.StartedAt.Local().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(out, "Duration: %s\n", formatClock(m.DurationMs))
	fmt.Fprintf(out, "Status:   %s\n", m.Status)
	fmt.Fprintf(out, "Folder:   %s\n", dir)
	if m.Error != "" {
		fmt.Fprintf(out, "Error:    %s\n", m.Error)
	}
	fmt.Fprintln(out)
	if t == nil || len(t.Segments) == 0 {
		fmt.Fprintln(out, "No transcript yet. Run: overheard transcribe "+m.ID)
	} else {
		for _, seg := range t.Segments {
			speaker := seg.Speaker
			if speaker == "" {
				speaker = speakerFor(seg.Origin)
			}
			fmt.Fprintf(out, "%8s  %-4s  %s\n", formatClock(seg.StartMs), speaker, seg.Text)
		}
	}
	if summary != nil {
		fmt.Fprintln(out)
		if summary.Text != "" {
			label := summary.TemplateName
			if label == "" {
				label = summary.Template
			}
			fmt.Fprintf(out, "Summary (%s, %s)\n\n", label, summary.Model)
			fmt.Fprintln(out, strings.TrimSpace(summary.Text))
		} else if summary.Error != "" {
			fmt.Fprintf(out, "Summary failed: %s\n", summary.Error)
		}
	}
	return nil
}

func truncate(s string, limit int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= limit {
		return string(runes)
	}
	if limit <= 3 {
		return string(runes[:limit])
	}
	return string(runes[:limit-3]) + "..."
}
