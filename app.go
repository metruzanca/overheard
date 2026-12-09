package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

	ui atomic.Pointer[ui]
}

func newAppState(sessionsDir, modelsDir string) *appState {
	ctx, cancel := context.WithCancel(context.Background())
	return &appState{sessionsDir: sessionsDir, modelsDir: modelsDir, ctx: ctx, cancel: cancel}
}

func (a *appState) attachUI(u *ui) { a.ui.Store(u) }

func (a *appState) getUI() *ui { return a.ui.Load() }

// state is a consistent snapshot for a freshly opened window.
func (a *appState) state() (*recorder, *session, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rec, a.sess, a.busy
}

func (a *appState) start() {
	ui := a.getUI()
	a.mu.Lock()
	if a.rec != nil || a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = true
	a.mu.Unlock()

	if ui != nil {
		ui.setBusy(true, "Preparing")
	}

	m, err := ensureModel(a.ctx, a.modelsDir, func(done, total int64) {
		if u := a.getUI(); u != nil {
			u.setProgress(float64(done)/float64(total), fmt.Sprintf("Downloading model, %d%%", 100*done/total))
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
		if u := a.getUI(); u != nil {
			u.setDevice(origin, dev)
		}
	}
	r.onFault = func(origin string, err error) {
		if u := a.getUI(); u != nil {
			u.showError(err.Error())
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

	if ui != nil {
		ui.setRecording(s, r)
	}
	logf("recording session %s to %s", s.Manifest.ID, s.Dir)
}

func (a *appState) finishStart(err error) {
	ui := a.getUI()
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()
	if ui != nil {
		ui.setBusy(false, "")
		if err != nil {
			ui.showError(err.Error())
		}
	}
	logf("could not start recording: %v", err)
}

func (a *appState) stop() {
	ui := a.getUI()
	a.mu.Lock()
	r, s, m := a.rec, a.sess, a.model
	a.rec, a.sess = nil, nil
	a.mu.Unlock()
	if r == nil {
		return
	}

	if ui != nil {
		ui.setBusy(true, "Stopping recording")
	}
	parts := r.stop(a.ctx)
	if ui != nil {
		ui.setIdle()
		ui.setBusy(true, "Saving audio")
		ui.refreshSessions()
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
			if ui != nil {
				ui.showError(err.Error())
				ui.setBusy(false, "")
			}
			return
		}
		logf("session %s finished: %s", s.Manifest.ID, filepath.Join(s.Dir, "transcript.md"))
		if ui != nil {
			ui.setBusy(false, "")
			ui.refreshSessions()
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
	if ui := a.getUI(); ui != nil {
		ui.setProgress(frac, msg)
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
			if u := a.getUI(); u != nil {
				u.setBusy(false, "")
				u.refreshSessions()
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
		if u := a.getUI(); u != nil {
			u.setBusy(true, "Preparing session")
		}
		if err := a.recover(s, m); err != nil {
			a.finishRetry(err)
			return
		}
	}()

}

func (a *appState) finishRetry(err error) {
	if ui := a.getUI(); ui != nil {
		ui.showError(err.Error())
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
func (a *appState) canDelete(dir string) (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.canDeleteLocked(dir)
}

func (a *appState) canDeleteLocked(dir string) (bool, string) {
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
func (a *appState) deleteSession(dir string) error {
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
func (a *appState) discard() {
	a.mu.Lock()
	r, s := a.rec, a.sess
	a.rec, a.sess = nil, nil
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
func (a *appState) shutdown() {
	a.mu.Lock()
	r, s := a.rec, a.sess
	busy := a.busy
	a.rec, a.sess = nil, nil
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
}
