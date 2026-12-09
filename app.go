package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// appState owns everything that outlives a single window: the model, the
// current recording and the session lifecycle.
type appState struct {
	sessionsDir string
	modelsDir   string

	ctx    context.Context
	cancel context.CancelFunc

	mu    sync.Mutex
	rec   *recorder
	sess  *session
	model modelSet
	busy  bool

	ui *ui
}

func newAppState(sessionsDir, modelsDir string) *appState {
	ctx, cancel := context.WithCancel(context.Background())
	return &appState{sessionsDir: sessionsDir, modelsDir: modelsDir, ctx: ctx, cancel: cancel}
}

func (a *appState) attachUI(u *ui) {
	a.mu.Lock()
	a.ui = u
	a.mu.Unlock()
}

func (a *appState) start() {
	a.mu.Lock()
	if a.rec != nil || a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.mu.Unlock()

	if a.ui != nil {
		a.ui.setBusy(true, "Preparing")
	}

	m, err := ensureModel(a.ctx, a.modelsDir, func(done, total int64) {
		if a.ui != nil {
			a.ui.setProgress(float64(done)/float64(total), fmt.Sprintf("Downloading model, %d%%", 100*done/total))
		}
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

	r := newRecorder(s)
	r.onDevices = func(origin string, dev audioDevice) {
		if a.ui != nil {
			a.ui.setDevice(origin, dev)
		}
	}
	r.onFault = func(origin string, err error) {
		if a.ui != nil {
			a.ui.showError(err.Error())
		}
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
	a.mu.Unlock()

	if a.ui != nil {
		a.ui.setRecording(s, r)
	}
	logf("recording session %s to %s", s.Manifest.ID, s.Dir)
}

func (a *appState) finishStart(err error) {
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
	if a.ui != nil {
		a.ui.setBusy(false, "")
		if err != nil {
			a.ui.showError(err.Error())
		}
	}
	logf("could not start recording: %v", err)
}

func (a *appState) stop() {
	a.mu.Lock()
	r, s, m := a.rec, a.sess, a.model
	a.rec, a.sess = nil, nil
	a.mu.Unlock()
	if r == nil {
		return
	}

	if a.ui != nil {
		a.ui.setBusy(true, "Stopping recording")
	}
	parts := r.stop(a.ctx)
	if a.ui != nil {
		a.ui.setIdle()
		a.ui.setBusy(true, "Saving audio")
	}

	a.mu.Lock()
	a.busy = true
	a.mu.Unlock()

	go func() {
		err := finalizeSession(a.ctx, s, parts, m, a.progress)
		a.mu.Lock()
		a.busy = false
		a.mu.Unlock()
		if err != nil {
			if a.ui != nil {
				a.ui.showError(err.Error())
				a.ui.setBusy(false, "")
			}
			return
		}
		logf("session %s finished: %s", s.Manifest.ID, filepath.Join(s.Dir, "transcript.md"))
		if a.ui != nil {
			a.ui.setBusy(false, "")
			a.ui.refreshSessions()
		}
	}()
}

func (a *appState) toggle() {
	a.mu.Lock()
	recording := a.rec != nil
	a.mu.Unlock()
	if recording {
		a.stop()
	} else {
		a.start()
	}
}

func (a *appState) progress(frac float64, msg string) {
	if a.ui != nil {
		a.ui.setProgress(frac, msg)
	}
}

// retry re-runs the pipeline for an unfinished session. It handles both
// "audio was never finalized" and "audio is fine but transcription failed".
func (a *appState) retry(dir string) {
	a.mu.Lock()
	if a.busy || a.rec != nil {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			a.busy = false
			a.mu.Unlock()
			if a.ui != nil {
				a.ui.setBusy(false, "")
				a.ui.refreshSessions()
			}
		}()

		s, err := openSession(dir)
		if err != nil {
			a.finishRetry(err)
			return
		}
		m, err := ensureModel(a.ctx, a.modelsDir, nil)
		if err != nil {
			a.finishRetry(err)
			return
		}
		if a.ui != nil {
			a.ui.setBusy(true, "Preparing session")
		}
		if err := a.recover(s, m); err != nil {
			a.finishRetry(err)
			return
		}
	}()

}

func (a *appState) finishRetry(err error) {
	if a.ui != nil {
		a.ui.showError(err.Error())
	}
	logf("retry failed: %v", err)
}

func (a *appState) recover(s *session, m modelSet) error {
	return a.recoverSession(a.ctx, s, m, a.progress)
}

func (a *appState) recoverSession(ctx context.Context, s *session, m modelSet, progress progressFunc) error {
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
			Device:     audioDevice{ID: meta.DeviceID, Name: meta.Device},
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

// shutdown saves whatever has been recorded so far and stops background work.
func (a *appState) shutdown() {
	a.mu.Lock()
	r, s := a.rec, a.sess
	busy := a.busy
	a.rec, a.sess = nil, nil
	a.mu.Unlock()

	if r != nil {
		parts := r.stop(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := finalizeAudio(ctx, s, parts, nil); err != nil {
			logf("shutdown: %v", err)
		} else {
			s.setStatus(statusPending, "")
			logf("shutdown: audio saved for %s", s.Manifest.ID)
		}
		cancel()
	}
	if busy {
		logf("shutdown while a session was being finalized; it will be offered for retry on next launch")
	}
	a.cancel()
}
