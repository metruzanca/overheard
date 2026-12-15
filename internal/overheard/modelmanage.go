package overheard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// modelDownloadState is the active download, if any.
type modelDownloadState struct {
	ID       string  `json:"id"`
	Running  bool    `json:"running"`
	Progress float64 `json:"progress"`
	Message  string  `json:"message"`
	Error    string  `json:"error"`
}

// modelView is one catalog entry as the UI sees it.
type modelView struct {
	ID             string           `json:"id"`
	Name           string           `json:"name"`
	Languages      string           `json:"languages"`
	Description    string           `json:"description"`
	Accuracy       int              `json:"accuracy"`
	Speed          int              `json:"speed"`
	LanguageCount  int              `json:"languageCount"`
	Recommendation string           `json:"recommendation,omitempty"`
	Size           int64            `json:"size"`
	InstalledSize  int64            `json:"installedSize"`
	Installed      bool             `json:"installed"`
	Langs          []languageOption `json:"langs,omitempty"`
	LanguageArg    string           `json:"languageArg,omitempty"`
}

// modelsView is the whole picker state.
type modelsView struct {
	Models      []modelView        `json:"models"`
	Selected    string             `json:"selected"`
	Language    string             `json:"language"`
	Download    modelDownloadState `json:"download"`
	Diarization diarizationView    `json:"diarization"`
}

// diarizationView is the speaker identification switch and its model pack.
type diarizationView struct {
	Enabled   bool               `json:"enabled"`
	Installed bool               `json:"installed"`
	Size      int64              `json:"size"`
	Download  modelDownloadState `json:"download"`
}

func (a *App) selectedModel() modelSpec {
	cfg := a.settingsSnapshot()
	if m, ok := modelByID(cfg.ModelID); ok {
		return m
	}
	return defaultModel()
}

func (a *App) selectedLanguage() string {
	return a.settingsSnapshot().Language
}

// applyModelFlags applies CLI overrides without persisting them.
func (a *App) applyModelFlags(id, language string) error {
	if id != "" {
		m, ok := modelByID(id)
		if !ok {
			return fmt.Errorf("unknown model %q", id)
		}
		a.mu.Lock()
		a.cfg.ModelID = m.ID
		a.mu.Unlock()
	}
	if language != "" {
		a.mu.Lock()
		a.cfg.Language = language
		a.mu.Unlock()
	}
	return nil
}

// applyDiarizeFlag applies a CLI override without persisting it.
func (a *App) applyDiarizeFlag(enabled bool) error {
	if enabled && !speakerIdentificationEnabled {
		return fmt.Errorf("speaker identification is disabled")
	}
	a.mu.Lock()
	a.cfg.Diarize = enabled
	a.mu.Unlock()
	return nil
}

// ensureModelFor serialises downloads so a background download and a Start
// cannot fetch the same archive twice.
func (a *App) ensureModelFor(spec modelSpec, language string, progress func(done, total int64)) (modelSet, error) {
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return ensureModel(a.ctx, a.modelsDir, spec, language, progress, func(msg string) {
		a.setProgress(1, msg)
	})
}

// setModel stores the choice and starts a background download when needed.
func (a *App) setModel(id, language string) error {
	spec, ok := modelByID(id)
	if !ok {
		spec = defaultModel()
	}
	a.mu.Lock()
	a.cfg.ModelID = spec.ID
	a.cfg.Language = language
	cfg := a.cfg
	a.mu.Unlock()
	if err := cfg.save(); err != nil {
		return err
	}
	a.startModelDownload(spec, language)
	return nil
}

// startModelDownload cancels any previous download and fetches spec in the
// background. It is a no-op when the model is already installed.
func (a *App) startModelDownload(spec modelSpec, language string) {
	if spec.ready(spec.dir(a.modelsDir)) {
		a.dlMu.Lock()
		a.dlGen++
		if a.dlCancel != nil {
			a.dlCancel()
			a.dlCancel = nil
		}
		a.dlState = modelDownloadState{}
		a.dlMu.Unlock()
		return
	}

	a.dlMu.Lock()
	a.dlGen++
	gen := a.dlGen
	if a.dlCancel != nil {
		a.dlCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.dlCancel = cancel
	a.dlState = modelDownloadState{ID: spec.ID, Running: true, Message: "Downloading " + spec.Name}
	a.dlMu.Unlock()

	phase := func(msg string) {
		a.dlMu.Lock()
		if a.dlGen == gen {
			a.dlState.Message = msg
		}
		a.dlMu.Unlock()
	}
	go func() {
		_, err := ensureModel(ctx, a.modelsDir, spec, language, func(done, total int64) {
			a.dlMu.Lock()
			if a.dlGen == gen && total > 0 {
				a.dlState.Progress = float64(done) / float64(total)
			}
			a.dlMu.Unlock()
		}, phase)
		a.dlMu.Lock()
		if a.dlGen == gen {
			a.dlState.Running = false
			a.dlState.Message = ""
			if err != nil {
				a.dlState.Error = err.Error()
			} else {
				a.dlState.Progress = 1
			}
			a.dlCancel = nil
		}
		a.dlMu.Unlock()
	}()
}

func (a *App) downloadState() modelDownloadState {
	a.dlMu.Lock()
	defer a.dlMu.Unlock()
	return a.dlState
}

// setDiarization stores the switch. Turning it on starts the model pack
// download; turning it off cancels an in-flight pack download.
func (a *App) setDiarization(enabled bool) error {
	if enabled && !speakerIdentificationEnabled {
		return fmt.Errorf("speaker identification is disabled")
	}
	a.mu.Lock()
	a.cfg.Diarize = enabled
	cfg := a.cfg
	a.mu.Unlock()
	if err := cfg.save(); err != nil {
		return err
	}
	if enabled {
		a.startDiarizationDownload()
	} else {
		a.cancelDiarizationDownload()
	}
	return nil
}

func (a *App) diarizationDownloadState() modelDownloadState {
	a.diarDlMu.Lock()
	defer a.diarDlMu.Unlock()
	return a.diarDlState
}

func (a *App) cancelDiarizationDownload() {
	a.diarDlMu.Lock()
	a.diarDlGen++
	if a.diarDlCancel != nil {
		a.diarDlCancel()
		a.diarDlCancel = nil
	}
	a.diarDlState = modelDownloadState{}
	a.diarDlMu.Unlock()
}

func (a *App) startDiarizationDownload() {
	if !speakerIdentificationEnabled {
		return
	}
	if speakerDiarization.ready(a.modelsDir) {
		a.cancelDiarizationDownload()
		return
	}
	a.diarDlMu.Lock()
	if a.diarDlState.Running {
		a.diarDlMu.Unlock()
		return
	}
	a.diarDlMu.Unlock()

	a.diarDlMu.Lock()
	a.diarDlGen++
	gen := a.diarDlGen
	if a.diarDlCancel != nil {
		a.diarDlCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.diarDlCancel = cancel
	a.diarDlState = modelDownloadState{ID: "diarization", Running: true, Message: "Downloading speaker models"}
	a.diarDlMu.Unlock()

	phase := func(msg string) {
		a.diarDlMu.Lock()
		if a.diarDlGen == gen {
			a.diarDlState.Message = msg
		}
		a.diarDlMu.Unlock()
	}
	go func() {
		a.modelMu.Lock()
		_, err := ensureDiarization(ctx, a.modelsDir, func(done, total int64) {
			a.diarDlMu.Lock()
			if a.diarDlGen == gen && total > 0 {
				a.diarDlState.Progress = float64(done) / float64(total)
			}
			a.diarDlMu.Unlock()
		}, phase)
		a.modelMu.Unlock()
		a.diarDlMu.Lock()
		if a.diarDlGen == gen {
			a.diarDlState.Running = false
			a.diarDlState.Message = ""
			if err != nil {
				a.diarDlState.Error = err.Error()
			} else {
				a.diarDlState.Progress = 1
			}
			a.diarDlCancel = nil
		}
		a.diarDlMu.Unlock()
	}()
}

// modelsView returns the catalog with the installed state and selection.
func (a *App) modelsView() modelsView {
	cfg := a.settingsSnapshot()
	selected := cfg.ModelID
	if _, ok := modelByID(selected); !ok {
		selected = defaultModel().ID
	}
	view := modelsView{
		Selected: selected,
		Language: cfg.Language,
		Download: a.downloadState(),
		Diarization: diarizationView{
			Enabled:   cfg.diarizationEnabled(),
			Installed: speakerDiarization.ready(a.modelsDir),
			Size:      speakerDiarization.size(),
			Download:  a.diarizationDownloadState(),
		},
	}
	for _, m := range modelCatalog {
		installed := m.ready(m.dir(a.modelsDir))
		mv := modelView{
			ID:             m.ID,
			Name:           m.Name,
			Languages:      m.Languages,
			Description:    m.Description,
			Accuracy:       m.Accuracy,
			Speed:          m.Speed,
			LanguageCount:  m.LanguageCount,
			Recommendation: m.Recommendation,
			Size:           m.Size,
			Installed:      installed,
			Langs:          m.Langs,
			LanguageArg:    m.LanguageArg,
		}
		if installed {
			mv.InstalledSize = dirSize(m.dir(a.modelsDir))
		}
		view.Models = append(view.Models, mv)
	}
	return view
}

// deleteModel removes an installed model that is not active or downloading.
func (a *App) deleteModel(id string) error {
	spec, ok := modelByID(id)
	if !ok {
		return fmt.Errorf("unknown model %q", id)
	}
	if a.selectedModel().ID == spec.ID {
		return fmt.Errorf("the active model cannot be deleted")
	}
	if d := a.downloadState(); d.Running && d.ID == spec.ID {
		return fmt.Errorf("the model is downloading")
	}
	return os.RemoveAll(spec.dir(a.modelsDir))
}

func dirSize(dir string) int64 {
	var total int64
	_ = filepath.Walk(dir, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// downloadModelForUI is the explicit download action, separate from selection.
func (a *App) downloadModelForUI(id string) error {
	spec, ok := modelByID(id)
	if !ok {
		return fmt.Errorf("unknown model %q", id)
	}
	if spec.ready(spec.dir(a.modelsDir)) {
		return nil
	}
	a.startModelDownload(spec, a.selectedLanguage())
	return nil
}

func modelSizeLabel(n int64) string {
	const mb = 1 << 20
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/float64(1<<30))
	}
	return fmt.Sprintf("%d MB", n/mb)
}
