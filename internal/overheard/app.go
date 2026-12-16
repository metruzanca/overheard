package overheard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
)

// DeviceStatus is the device a recorder part is using.
type DeviceStatus struct {
	Name  string `json:"name"`
	Muted bool   `json:"muted"`
}

// Status is a snapshot of everything the UI and the tray need to render. It
// crosses the daemon boundary as JSON.
type Status struct {
	Recording       bool         `json:"recording"`
	Busy            bool         `json:"busy"`
	Session         string       `json:"session"`
	ElapsedMs       int64        `json:"elapsedMs"`
	Progress        float64      `json:"progress"`
	Message         string       `json:"message"`
	Error           string       `json:"error"`
	Mic             DeviceStatus `json:"mic"`
	System          DeviceStatus `json:"system"`
	Model           string       `json:"model"`
	Tray            bool         `json:"tray"`
	Diarize         bool         `json:"diarize"`
	SummaryTemplate string       `json:"summaryTemplate"`
	SummaryReady    bool         `json:"summaryReady"`
	SummaryKeySet   bool         `json:"summaryKeySet"`
}

// App owns everything that outlives a single window: the model, the current
// recording and the session lifecycle. It has no UI dependencies so it can run
// in the tray daemon.
type App struct {
	sessionsDir string
	modelsDir   string

	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	rec      *recorder
	sess     *session
	model    modelSet
	busy     bool
	progress float64
	message  string
	lastErr  string
	mic      DeviceStatus
	system   DeviceStatus
	cfg      settings

	// summaryKeySet reports whether an API key is available, from secrets or
	// the environment. The record page hides its template picker without one.
	summaryKeySet bool

	modelMu  sync.Mutex
	dlMu     sync.Mutex
	dlGen    uint64
	dlCancel context.CancelFunc
	dlState  modelDownloadState

	diarDlMu     sync.Mutex
	diarDlGen    uint64
	diarDlCancel context.CancelFunc
	diarDlState  modelDownloadState

	shutdownOnce sync.Once
	trayUp       atomic.Bool
}

func New(sessionsDir, modelsDir string) *App {
	return NewWithContext(context.Background(), sessionsDir, modelsDir)
}

// NewWithContext ties background work to ctx. Cancelling it, for example from
// a SIGTERM handler, stops capture and any running process.
func NewWithContext(ctx context.Context, sessionsDir, modelsDir string) *App {
	ctx, cancel := context.WithCancel(ctx)
	return &App{
		sessionsDir:   sessionsDir,
		modelsDir:     modelsDir,
		ctx:           ctx,
		cancel:        cancel,
		cfg:           loadSettings(),
		summaryKeySet: availableSummaryKey(),
	}
}

func (a *App) settingsSnapshot() settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg
}

// setDevices stores the device choices. It takes effect on the next poll, so
// a running recording rotates to the new device on its own.
func (a *App) setDevices(mic, system string) error {
	a.mu.Lock()
	a.cfg.MicSource = mic
	a.cfg.SystemSink = system
	cfg := a.cfg
	a.mu.Unlock()
	return cfg.save()
}

func (a *App) resolveTargets(ctx context.Context) (mic, system audioDevice, err error) {
	return resolveTargets(ctx, a.settingsSnapshot())
}

// decodeSetupFor attaches the speaker models when the setting is on. A failed
// download is not fatal: transcription continues with origin labels and the
// transcript carries a warning.
func (a *App) decodeSetupFor(m modelSet, progress progressFunc) decodeSetup {
	cfg := a.settingsSnapshot()
	setup := decodeSetup{Model: m, EchoReduction: !cfg.DisableEchoReduction}
	if !cfg.diarizationEnabled() {
		return setup
	}
	d, err := a.ensureDiarizationFor(progress)
	if err != nil {
		setup.DiarizeWarning = "Speaker identification was skipped: " + err.Error()
		logf("speaker identification unavailable: %v", err)
		return setup
	}
	setup.Diarizer = &d
	return setup
}

// setEchoReduction stores the audio processing switch. Echo reduction is on
// unless this is set to false, so a fresh profile benefits without setup.
func (a *App) setEchoReduction(enabled bool) error {
	a.mu.Lock()
	a.cfg.DisableEchoReduction = !enabled
	cfg := a.cfg
	a.mu.Unlock()
	return cfg.save()
}

// ensureDiarizationFor serialises speaker model downloads with speech model
// downloads. progress is the session-level value, so the pack fills the bar
// up to five percent before transcription starts.
func (a *App) ensureDiarizationFor(progress progressFunc) (diarizationSet, error) {
	if !speakerIdentificationEnabled {
		return diarizationSet{}, fmt.Errorf("speaker identification is disabled")
	}
	a.modelMu.Lock()
	defer a.modelMu.Unlock()
	return ensureDiarization(a.ctx, a.modelsDir, func(done, total int64) {
		if progress != nil && total > 0 {
			progress(0.05*float64(done)/float64(total), fmt.Sprintf("Downloading speaker models, %d%%", 100*done/total))
		}
	}, func(msg string) {
		if progress != nil {
			progress(0.05, msg)
		}
	})
}

// sessionDir validates that dir is a direct child of the sessions root and
// returns its cleaned path. Every per-session edit uses it so a D-Bus caller
// cannot reach outside the sessions folder.
func (a *App) sessionDir(dir string) (string, error) {
	root := filepath.Clean(a.sessionsDir)
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.ContainsRune(rel, os.PathSeparator) {
		return "", fmt.Errorf("refusing to touch %s: not a session directory", dir)
	}
	return dir, nil
}

// renameSession changes the display name stored in session.json. The active
// recording shares its session pointer with the daemon, so it can be renamed
// while recording; an in-flight finalization is left alone.
func (a *App) renameSession(dir, name string) error {
	clean, err := normalizeSessionName(name)
	if err != nil {
		return err
	}
	dir, err = a.sessionDir(dir)
	if err != nil {
		return err
	}
	a.mu.Lock()
	active := a.sess
	busy := a.busy
	a.mu.Unlock()
	if active != nil && active.Dir == dir {
		return active.setName(clean)
	}
	if busy {
		return fmt.Errorf("wait for the current session to finish")
	}
	s, err := openSession(dir)
	if err != nil {
		return err
	}
	return s.setName(clean)
}

// renameSessionSpeaker is the daemon-side rename guard. A live pipeline owns
// its transcript, so it may not be edited.
func (a *App) renameSessionSpeaker(dir, id, label string) error {
	dir, err := a.sessionDir(dir)
	if err != nil {
		return err
	}
	a.mu.Lock()
	busy := a.busy
	recording := a.rec != nil && a.sess != nil && a.sess.Dir == dir
	a.mu.Unlock()
	if busy {
		return fmt.Errorf("wait for the current session to finish")
	}
	if recording {
		return fmt.Errorf("stop the recording first")
	}
	return renameSpeaker(dir, id, label)
}

// Status returns a consistent snapshot of the app.
func (a *App) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	model := a.cfg.ModelID
	if model == "" {
		model = defaultModelID
	}
	st := Status{
		Busy:            a.busy,
		Progress:        a.progress,
		Message:         a.message,
		Error:           a.lastErr,
		Mic:             a.mic,
		System:          a.system,
		Model:           model,
		Tray:            a.trayUp.Load(),
		Diarize:         a.cfg.diarizationEnabled(),
		SummaryTemplate: a.cfg.SummaryTemplate,
		SummaryReady:    a.cfg.SummaryBaseURL != "" && a.cfg.SummaryModel != "",
		SummaryKeySet:   a.summaryKeySet,
	}
	if a.rec != nil {
		st.Recording = true
		st.ElapsedMs = a.rec.elapsedMs()
		if a.sess != nil {
			st.Session = a.sess.Manifest.ID
		}
	}
	return st
}

func (a *App) setProgress(frac float64, msg string) {
	a.mu.Lock()
	a.progress = frac
	a.message = msg
	a.mu.Unlock()
}

func (a *App) reportProgress(frac float64, msg string) {
	a.setProgress(frac, msg)
}

func (a *App) setError(err error) {
	a.mu.Lock()
	a.lastErr = err.Error()
	a.mu.Unlock()
	logf("error: %v", err)
}

func (a *App) start() {
	a.startNamed("")
}

func (a *App) startNamed(rawName string) {
	name, err := normalizeSessionName(rawName)
	if err != nil {
		a.setError(err)
		return
	}
	a.mu.Lock()
	if a.rec != nil || a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.lastErr = ""
	a.progress = 0
	a.message = "Preparing"
	a.mu.Unlock()

	if mic, sink, err := a.resolveTargets(a.ctx); err == nil {
		micSt := DeviceStatus{Name: mic.Name, Muted: deviceMuted(a.ctx, mic)}
		sysSt := DeviceStatus{Name: sink.Name, Muted: deviceMuted(a.ctx, sink)}
		a.mu.Lock()
		a.mic = micSt
		a.system = sysSt
		a.mu.Unlock()
	}

	spec := a.selectedModel()
	m, err := a.ensureModelFor(spec, a.selectedLanguage(), func(done, total int64) {
		a.setProgress(float64(done)/float64(total), fmt.Sprintf("Downloading model, %d%%", 100*done/total))
	})
	if err != nil {
		a.finishStart(err)
		return
	}
	s, err := createSession(a.sessionsDir)
	if err != nil {
		a.finishStart(err)
		return
	}
	if name != "" {
		if err := s.setName(name); err != nil {
			s.setStatus(statusFailed, err.Error())
			a.finishStart(err)
			return
		}
	}
	s.setModel(m.Spec.ID)
	s.setSummaryTemplate(a.settingsSnapshot().SummaryTemplate)
	if a.settingsSnapshot().diarizationEnabled() && !speakerDiarization.ready(a.modelsDir) {
		a.startDiarizationDownload()
	}

	r := newRecorder(s)
	r.resolve = a.resolveTargets
	r.onDevices = func(origin string, dev audioDevice) {
		st := DeviceStatus{Name: dev.Name, Muted: deviceMuted(a.ctx, dev)}
		a.mu.Lock()
		if origin == originSystem {
			a.system = st
		} else {
			a.mic = st
		}
		a.mu.Unlock()
	}
	r.onFault = func(origin string, err error) {
		a.setError(err)
	}
	if err := r.start(a.ctx); err != nil {
		s.setStatus(statusFailed, err.Error())
		a.finishStart(err)
		return
	}

	a.mu.Lock()
	a.rec = r
	a.sess = s
	a.model = m
	a.busy = false
	a.progress = 0
	a.message = ""
	a.mu.Unlock()
	logf("recording session %s to %s", s.Manifest.ID, s.Dir)
}

func (a *App) finishStart(err error) {
	a.mu.Lock()
	a.busy = false
	a.progress = 0
	a.message = ""
	if err != nil {
		a.lastErr = err.Error()
	}
	a.mu.Unlock()
	logf("could not start recording: %v", err)
}

func (a *App) stop() {
	a.mu.Lock()
	r, s, m := a.rec, a.sess, a.model
	a.rec, a.sess = nil, nil
	a.busy = r != nil
	a.progress = 0
	if r != nil {
		a.message = "Saving audio"
	}
	a.mu.Unlock()
	if r == nil {
		return
	}

	parts := r.stop(a.ctx)
	go func() {
		setup := a.decodeSetupFor(m, a.reportProgress)
		err := finalizeSession(a.ctx, s, parts, setup, a.reportProgress)
		a.mu.Lock()
		a.busy = false
		a.progress = 0
		a.message = ""
		if err != nil {
			a.lastErr = err.Error()
		}
		a.mu.Unlock()
		if err != nil {
			logf("session %s failed: %v", s.Manifest.ID, err)
			return
		}
		// A chosen template makes Stop produce the summary without another
		// click. A summary failure stays in summary.json; it is not a
		// recording failure.
		a.autoSummarize(a.ctx, s, a.reportProgress)
		logf("session %s finished: %s", s.Manifest.ID, filepath.Join(s.Dir, "transcript.md"))
	}()
}

func (a *App) toggle() {
	a.mu.Lock()
	recording := a.rec != nil
	a.mu.Unlock()
	if recording {
		a.stop()
	} else {
		a.start()
	}
}

// retry re-runs the pipeline for an unfinished session with the active model.
func (a *App) retry(dir string) error {
	return a.retryWith(dir, a.selectedModel(), a.selectedLanguage())
}

// retranscribe re-runs a session with an explicit model, without changing the
// active selection.
func (a *App) retranscribe(dir, modelID, language string) error {
	spec, ok := modelByID(modelID)
	if !ok {
		spec = a.selectedModel()
	}
	return a.retryWith(dir, spec, language)
}

func (a *App) retryWith(dir string, spec modelSpec, language string) error {
	a.mu.Lock()
	if a.rec != nil {
		a.mu.Unlock()
		return fmt.Errorf("stop the recording first")
	}
	if a.busy {
		a.mu.Unlock()
		return fmt.Errorf("wait for the current session to finish")
	}
	a.busy = true
	a.lastErr = ""
	a.progress = 0
	a.message = "Preparing session"
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			a.busy = false
			a.progress = 0
			a.message = ""
			a.mu.Unlock()
		}()

		s, err := openSession(dir)
		if err != nil {
			a.setError(err)
			return
		}
		m, err := a.ensureModelFor(spec, language, nil)
		if err != nil {
			a.setError(err)
			return
		}
		if err := a.recover(s, a.decodeSetupFor(m, nil)); err != nil {
			a.setError(err)
			return
		}
		// A session that was recorded with a template but failed to finalize
		// gets its summary on retry, unless one was already made.
		if _, err := readSummary(s.Dir); err != nil {
			a.autoSummarize(a.ctx, s, a.reportProgress)
		}
	}()
	return nil
}

// recoverInterrupted salvages recordings left behind by a crash. Their Ogg
// parts are already on disk and the manifest was saved as each part started,
// so assembling the tracks is enough to turn them into pending sessions that
// can be played and transcribed. It does not transcribe.
func (a *App) recoverInterrupted() {
	a.mu.Lock()
	if a.rec != nil || a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.message = "Recovering audio"
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.busy = false
		a.message = ""
		a.mu.Unlock()
	}()

	entries, err := os.ReadDir(a.sessionsDir)
	if err != nil {
		return
	}
	reduceEcho := !a.settingsSnapshot().DisableEchoReduction
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(a.sessionsDir, e.Name())
		s, err := openSession(dir)
		if err != nil || (s.Manifest.Status != statusRecording && s.Manifest.Status != statusInterrupted) || recordingAlive(dir) {
			continue
		}
		if fileExists(trackPath(dir, originMic)) || fileExists(trackPath(dir, originSystem)) {
			continue
		}
		parts := partsFromManifest(s)
		if len(parts) == 0 {
			s.setStatus(statusInterrupted, "recording was interrupted")
			continue
		}
		logf("recovering interrupted session %s", s.Manifest.ID)
		if err := finalizeAudio(a.ctx, s, parts, reduceEcho, nil); err != nil {
			logf("recover %s: %v", s.Manifest.ID, err)
			continue
		}
		s.setStatus(statusPending, "")
		logf("recovered audio for %s", s.Manifest.ID)
	}
}

func (a *App) recover(s *session, setup decodeSetup) error {
	return a.recoverSession(a.ctx, s, setup, a.reportProgress)
}

func (a *App) recoverSession(ctx context.Context, s *session, setup decodeSetup, progress progressFunc) error {
	needAudio := !fileExists(trackPath(s.Dir, originMic)) && !fileExists(trackPath(s.Dir, originSystem))
	if needAudio {
		parts := partsFromManifest(s)
		if len(parts) == 0 {
			return fmt.Errorf("session %s has no audio to recover", s.Manifest.ID)
		}
		if err := finalizeAudio(ctx, s, parts, setup.EchoReduction, progress); err != nil {
			return err
		}
	}
	return transcribeSession(ctx, s, setup, progress)
}

func partsFromManifest(s *session) []*part {
	s.mu.Lock()
	metas := append([]partMeta(nil), s.Manifest.Parts...)
	dir := s.Dir
	s.mu.Unlock()
	var out []*part
	for _, meta := range metas {
		name := meta.File
		if name == "" {
			// Older manifests omitted the filename. Prefer the legacy raw
			// part if it exists, then the streamed Ogg part.
			name = fmt.Sprintf("%03d-%s.pcm", meta.Index, meta.Origin)
			if _, err := os.Stat(filepath.Join(dir, "parts", name)); err != nil {
				name = fmt.Sprintf("%03d-%s.ogg", meta.Index, meta.Origin)
			}
		}
		file := filepath.Join(dir, "parts", name)
		info, err := os.Stat(file)
		if err != nil || info.Size() == 0 {
			continue
		}
		duration := meta.DurationMs
		if duration == 0 && strings.HasSuffix(file, ".ogg") {
			duration = oggDurationMs(file)
		}
		p := &part{
			Index:      meta.Index,
			Origin:     meta.Origin,
			Device:     audioDevice{Name: meta.Device, Sink: strings.HasSuffix(meta.Device, ".monitor")},
			StartMs:    meta.StartMs,
			DurationMs: duration,
			File:       file,
			Bytes:      info.Size(),
			done:       make(chan struct{}),
		}
		close(p.done)
		out = append(out, p)
	}
	return out
}

// canDelete reports whether a session may be removed right now. A live
// recording or a running pipeline owns its files.
func (a *App) canDelete(dir string) (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.canDeleteLocked(dir)
}

func (a *App) canDeleteLocked(dir string) (bool, string) {
	if a.busy {
		return false, "wait for the current session to finish"
	}
	if a.rec != nil && a.sess != nil && a.sess.Dir == dir {
		return false, "stop the recording first"
	}
	return true, ""
}

// deleteSession removes a finished session's audio and transcript. The path
// must be a direct child of the sessions root.
func (a *App) deleteSession(dir string) error {
	dir, err := a.sessionDir(dir)
	if err != nil {
		return err
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if ok, why := a.canDeleteLocked(dir); !ok {
		return fmt.Errorf("cannot delete session: %s", why)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	logf("deleted session %s", dir)
	return nil
}

// discard stops the current recording and removes its session folder without
// transcribing anything.
func (a *App) discard() {
	a.mu.Lock()
	r, s := a.rec, a.sess
	a.rec, a.sess = nil, nil
	a.busy = false
	a.mu.Unlock()

	if r != nil {
		r.stop(context.Background())
	}
	if s != nil {
		if err := os.RemoveAll(s.Dir); err != nil {
			logf("discard %s: %v", s.Dir, err)
			return
		}
		logf("discarded session %s", s.Dir)
	}
}

// shutdown saves whatever has been recorded so far and stops background work.
// It runs at most once, so a signal and an interactive quit cannot race.
func (a *App) shutdown() {
	a.shutdownOnce.Do(func() {
		a.mu.Lock()
		r, s := a.rec, a.sess
		busy := a.busy
		a.rec, a.sess = nil, nil
		a.busy = false
		a.mu.Unlock()

		if r != nil {
			parts := r.stop(context.Background())
			if err := finalizeAudio(context.Background(), s, parts, !a.settingsSnapshot().DisableEchoReduction, nil); err != nil {
				logf("shutdown: %v", err)
			} else {
				s.setStatus(statusPending, "")
				logf("shutdown: audio saved for %s", s.Manifest.ID)
			}
		}
		if busy {
			logf("shutdown while a session was being finalized; it will be offered for retry on next launch")
		}
		a.cancel()
	})
}
