package overheard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// errInterrupted reports that a command stopped early because of a signal.
// Main turns it into exit code 130. Audio recorded so far is still saved.
var errInterrupted = errors.New("interrupted")

// Record captures both tracks for d and transcribes them without a UI.
func (a *App) Record(d time.Duration) error {
	if err := a.checkTools(); err != nil {
		return err
	}
	var last string
	progress := progressPrinter(&last)

	m, err := a.ensureModelFor(a.selectedModel(), a.selectedLanguage(), nil)
	if err != nil {
		return err
	}
	s, err := createSession(a.sessionsDir)
	if err != nil {
		return err
	}
	s.setModel(m.Spec.ID)
	s.setSummaryTemplate(a.settingsSnapshot().SummaryTemplate)
	r := newRecorder(s)
	r.resolve = a.resolveTargets
	if err := r.start(a.ctx); err != nil {
		s.setStatus(statusFailed, err.Error())
		return err
	}
	fmt.Fprintf(os.Stderr, "recording %s for %s\n", s.Dir, d)
	interrupted := false
	select {
	case <-time.After(d):
	case <-a.ctx.Done():
		interrupted = true
		fmt.Fprintln(os.Stderr, "interrupted; saving what was recorded")
	}
	parts := r.stop(context.Background())

	if interrupted {
		// Archive the audio only. Transcription can be retried later.
		if err := finalizeAudio(context.Background(), s, parts, !a.settingsSnapshot().DisableEchoReduction, progress); err != nil {
			return err
		}
		s.setStatus(statusPending, "")
		fmt.Println(s.Dir)
		return errInterrupted
	}

	if err := finalizeSession(a.ctx, s, parts, a.decodeSetupFor(m, progress), progress); err != nil {
		return err
	}
	if s.summaryTemplate() != "" {
		a.autoSummarize(a.ctx, s, progress)
		if sf, err := readSummary(s.Dir); err == nil && sf.Error != "" {
			fmt.Fprintf(os.Stderr, "summary: %s\n", sf.Error)
		}
	}
	fmt.Println(s.Dir)
	return nil
}

// Transcribe re-runs the pipeline for an existing session directory.
func (a *App) Transcribe(dir string) error {
	if err := a.checkTools(); err != nil {
		return err
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	s, err := openSession(abs)
	if err != nil {
		return err
	}
	m, err := a.ensureModelFor(a.selectedModel(), a.selectedLanguage(), nil)
	if err != nil {
		return err
	}
	var last string
	progress := progressPrinter(&last)
	return a.recoverSession(context.Background(), s, a.decodeSetupFor(m, progress), progress)
}

func progressPrinter(last *string) progressFunc {
	return func(frac float64, msg string) {
		if msg == "" || msg == *last {
			return
		}
		*last = msg
		fmt.Fprintf(os.Stderr, "[%3.0f%%] %s\n", frac*100, msg)
	}
}

var pipelineTools = []string{"parec", "pactl", "ffmpeg", "sherpa-onnx-offline"}

func checkPipelineTools() error {
	for _, tool := range pipelineTools {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("%s is not on PATH; run inside the project nix shell", tool)
		}
	}
	return nil
}

var diarizationTool = "sherpa-onnx-offline-speaker-diarization"

// checkTools also requires the diarization binary when the feature is on.
func (a *App) checkTools() error {
	if err := checkPipelineTools(); err != nil {
		return err
	}
	if a.settingsSnapshot().diarizationEnabled() {
		if _, err := exec.LookPath(diarizationTool); err != nil {
			return fmt.Errorf("%s is not on PATH; run inside the project nix shell", diarizationTool)
		}
	}
	return nil
}
