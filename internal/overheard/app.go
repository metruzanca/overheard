package overheard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DeviceStatus is the device a recorder part is using.
type DeviceStatus struct {
	Name  string `json:"name"`
	Muted bool   `json:"muted"`
}

// Status is a snapshot of everything the UI and the tray need to render. It
// crosses the daemon boundary as JSON.
type Status struct {
	Recording bool         `json:"recording"`
	Busy      bool         `json:"busy"`
	Session   string       `json:"session"`
	ElapsedMs int64        `json:"elapsedMs"`
	Progress  float64      `json:"progress"`
	Message   string       `json:"message"`
	Error     string       `json:"error"`
	Mic       DeviceStatus `json:"mic"`
	System    DeviceStatus `json:"system"`
	Model     string       `json:"model"`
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

	modelMu  sync.Mutex
	dlMu     sync.Mutex
	dlGen    uint64
	dlCancel context.CancelFunc
	dlState  modelDownloadState

	shutdownOnce sync.Once
}

func New(sessionsDir, modelsDir string) *App {
	return NewWithContext(context.Background(), sessionsDir, modelsDir)
}

// NewWithContext ties background work to ctx. Cancelling it, for example from
// a SIGTERM handler, stops capture and any running process.
func NewWithContext(ctx context.Context, sessionsDir, modelsDir string) *App {
	ctx, cancel := context.WithCancel(ctx)
	return &App{
		sessionsDir: sessionsDir,
		modelsDir:   modelsDir,
		ctx:         ctx,
		cancel:      cancel,
		cfg:         loadSettings(),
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

// Status returns a consistent snapshot of the app.
func (a *App) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	model := a.cfg.ModelID
	if model == "" {
		model = defaultModelID
	}
	st := Status{
		Busy:     a.busy,
		Progress: a.progress,
		Message:  a.message,
		Error:    a.lastErr,
		Mic:      a.mic,
		System:   a.system,
		Model:    model,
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
	s.setModel(m.Spec.ID)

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
		err := finalizeSession(a.ctx, s, parts, m, a.reportProgress)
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
func (a *App) retry(dir string) {
	a.retryWith(dir, a.selectedModel(), a.selectedLanguage())
}

// retranscribe re-runs a session with an explicit model, without changing the
// active selection.
func (a *App) retranscribe(dir, modelID, language string) {
	spec, ok := modelByID(modelID)
	if !ok {
		spec = a.selectedModel()
	}
	a.retryWith(dir, spec, language)
}

func (a *App) retryWith(dir string, spec modelSpec, language string) {
	a.mu.Lock()
	if a.busy || a.rec != nil {
		a.mu.Unlock()
		return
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
		if err := a.recover(s, m); err != nil {
			a.setError(err)
		}
	}()
}

func (a *App) recover(s *session, m modelSet) error {
	return a.recoverSession(a.ctx, s, m, a.reportProgress)
}

func (a *App) recoverSession(ctx context.Context, s *session, m modelSet, progress progressFunc) error {
	needAudio := !fileExists(trackPath(s.Dir, originMic)) && !fileExists(trackPath(s.Dir, originSystem))
	if needAudio {
		parts := partsFromManifest(s)
		if len(parts) == 0 {
			return fmt.Errorf("session %s has no audio to recover", s.Manifest.ID)
		}
		if err := finalizeAudio(ctx, s, parts, progress); err != nil {
			return err
		}
	}
	return transcribeSession(ctx, s, m, progress)
}

func partsFromManifest(s *session) []*part {
	s.mu.Lock()
	metas := append([]partMeta(nil), s.Manifest.Parts...)
	dir := s.Dir
	s.mu.Unlock()
	var out []*part
	for _, meta := range metas {
		file := filepath.Join(dir, "parts", fmt.Sprintf("%03d-%s.pcm", meta.Index, meta.Origin))
		info, err := os.Stat(file)
		if err != nil {
			continue
		}
		p := &part{
			Index:      meta.Index,
			Origin:     meta.Origin,
			Device:     audioDevice{Name: meta.Device, Sink: strings.HasSuffix(meta.Device, ".monitor")},
			StartMs:    meta.StartMs,
			DurationMs: meta.DurationMs,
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
	root := filepath.Clean(a.sessionsDir)
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.ContainsRune(rel, os.PathSeparator) {
		return fmt.Errorf("refusing to delete %s: not a session directory", dir)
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
			if err := finalizeAudio(context.Background(), s, parts, nil); err != nil {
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
