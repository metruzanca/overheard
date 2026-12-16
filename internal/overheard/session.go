package overheard

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

const transcriptSchema = 2

const maxSessionNameRunes = 120

// normalizeSessionName trims and collapses whitespace so a name stays one
// line. An empty name clears the custom title and falls back to the date.
func normalizeSessionName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > maxSessionNameRunes {
		return "", fmt.Errorf("session name is longer than %d characters", maxSessionNameRunes)
	}
	return name, nil
}

const (
	statusRecording    = "recording"
	statusFinalizing   = "finalizing"
	statusTranscribing = "transcribing"
	statusDone         = "done"
	statusFailed       = "failed"
	statusPending      = "pending"
	statusInterrupted  = "interrupted"
)

var (
	originMic    = "mic"
	originSystem = "system"
	origins      = []string{originMic, originSystem}
)

func speakerFor(origin string) string {
	if origin == originSystem {
		return "Them"
	}
	return "Me"
}

func logf(format string, args ...any) {
	log.Printf(format, args...)
}

type partMeta struct {
	Index      int    `json:"index"`
	Origin     string `json:"origin"`
	Device     string `json:"device"`
	StartMs    int64  `json:"start_ms"`
	DurationMs int64  `json:"duration_ms"`
	File       string `json:"file,omitempty"`
}

type sessionManifest struct {
	Schema          int               `json:"schema"`
	ID              string            `json:"id"`
	Name            string            `json:"name,omitempty"`
	StartedAt       time.Time         `json:"started_at"`
	EndedAt         *time.Time        `json:"ended_at,omitempty"`
	Status          string            `json:"status"`
	Error           string            `json:"error,omitempty"`
	Model           string            `json:"model,omitempty"`
	SummaryTemplate string            `json:"summary_template,omitempty"`
	DurationMs      int64             `json:"duration_ms"`
	Parts           []partMeta        `json:"parts"`
	Tracks          map[string]string `json:"tracks,omitempty"`
}

type session struct {
	mu       sync.Mutex
	Dir      string
	Manifest sessionManifest
}

func createSession(root string) (*session, error) {
	now := time.Now()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("create sessions directory: %w", err)
	}
	id := now.Format("20060102-150405")
	dir := filepath.Join(root, id)
	for n := 2; ; n++ {
		err := os.Mkdir(dir, 0o700)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return nil, err
		}
		dir = filepath.Join(root, fmt.Sprintf("%s-%d", id, n))
		id = fmt.Sprintf("%s-%d", now.Format("20060102-150405"), n)
	}
	if err := os.MkdirAll(filepath.Join(dir, "parts"), 0o700); err != nil {
		return nil, err
	}
	s := &session{Dir: dir, Manifest: sessionManifest{
		Schema:    transcriptSchema,
		ID:        id,
		StartedAt: now,
		Status:    statusRecording,
	}}
	if err := s.save(); err != nil {
		return nil, err
	}
	return s, nil
}

func openSession(dir string) (*session, error) {
	data, err := os.ReadFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return nil, err
	}
	var m sessionManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse session.json: %w", err)
	}
	return &session{Dir: dir, Manifest: m}, nil
}

const lockFileName = "recording.lock"

// lockRecording takes an exclusive advisory lock on a session so other
// processes can tell that it is being recorded. The kernel drops the lock when
// the process exits, however it exits, so a crash cannot leave a session
// looking live.
func lockRecording(dir string) (*os.File, error) {
	path := filepath.Join(dir, lockFileName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func unlockRecording(f *os.File, dir string) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
	_ = os.Remove(filepath.Join(dir, lockFileName))
}

// recordingAlive reports whether a session is still held by a running
// recorder. A missing lock file means the session predates locking or was
// already cleaned up, so it must not be treated as live.
func recordingAlive(dir string) bool {
	f, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func (s *session) save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked()
}

func (s *session) saveLocked() error {
	data, err := json.MarshalIndent(s.Manifest, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.Dir, "session.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.Dir, "session.json"))
}

func (s *session) setStatus(status, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Manifest.Status = status
	s.Manifest.Error = errMsg
	_ = s.saveLocked()
}

func (s *session) setName(name string) error {
	clean, err := normalizeSessionName(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Manifest.Name = clean
	return s.saveLocked()
}

func (s *session) name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Manifest.Name
}

func (s *session) setModel(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Manifest.Model = id
	_ = s.saveLocked()
}

// setSummaryTemplate records the template chosen for this session. It can
// change mid-recording, and it survives a crash so a retry still summarizes.
func (s *session) setSummaryTemplate(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Manifest.SummaryTemplate = id
	_ = s.saveLocked()
}

func (s *session) summaryTemplate() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Manifest.SummaryTemplate
}

func (s *session) setParts(parts []*part) {
	s.mu.Lock()
	defer s.mu.Unlock()
	metas := make([]partMeta, 0, len(parts))
	for _, p := range parts {
		metas = append(metas, partMeta{
			Index:      p.Index,
			Origin:     p.Origin,
			Device:     p.Device.Name,
			StartMs:    p.StartMs,
			DurationMs: p.DurationMs,
			File:       filepath.Base(p.File),
		})
	}
	s.Manifest.Parts = metas
	s.updateDurationLocked()
	_ = s.saveLocked()
}

// upsertPart records one part as soon as it starts and updates it when it
// stops. The manifest is saved continuously so a crash leaves enough metadata
// to assemble the audio that already reached disk.
func (s *session) upsertPart(meta partMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	replaced := false
	for i := range s.Manifest.Parts {
		if s.Manifest.Parts[i].Index == meta.Index {
			s.Manifest.Parts[i] = meta
			replaced = true
			break
		}
	}
	if !replaced {
		s.Manifest.Parts = append(s.Manifest.Parts, meta)
	}
	s.updateDurationLocked()
	_ = s.saveLocked()
}

func (s *session) updateDurationLocked() {
	var end int64
	for _, p := range s.Manifest.Parts {
		if p.StartMs+p.DurationMs > end {
			end = p.StartMs + p.DurationMs
		}
	}
	s.Manifest.DurationMs = end
}

func (s *session) setTrack(origin, filename string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Manifest.Tracks == nil {
		s.Manifest.Tracks = make(map[string]string)
	}
	s.Manifest.Tracks[origin] = filename
	_ = s.saveLocked()
}

func (s *session) track(origin string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	name := s.Manifest.Tracks[origin]
	if name == "" {
		return ""
	}
	return filepath.Join(s.Dir, name)
}

// sessionSummary is what the browser lists.
type sessionSummary struct {
	Dir             string    `json:"dir"`
	ID              string    `json:"id"`
	Name            string    `json:"name,omitempty"`
	StartedAt       time.Time `json:"started_at"`
	DurationMs      int64     `json:"duration_ms"`
	Status          string    `json:"status"`
	Error           string    `json:"error,omitempty"`
	Snippet         string    `json:"snippet,omitempty"`
	Model           string    `json:"model,omitempty"`
	HasAudio        bool      `json:"has_audio"`
	HasText         bool      `json:"has_text"`
	Diarized        bool      `json:"diarized"`
	SummaryTemplate string    `json:"summary_template,omitempty"`
	HasSummary      bool      `json:"has_summary"`
	SummaryError    string    `json:"summary_error,omitempty"`
}

// sameSummaries reports whether the visible session list is unchanged. The
// window uses it to avoid rebuilding rows and re-rendering the transcript on
// every poll.
func sameSummaries(a, b []sessionSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Dir != y.Dir || x.ID != y.ID || x.Name != y.Name || x.Status != y.Status ||
			x.DurationMs != y.DurationMs || x.Snippet != y.Snippet ||
			x.Model != y.Model || x.Error != y.Error ||
			x.HasAudio != y.HasAudio || x.HasText != y.HasText ||
			x.Diarized != y.Diarized || !x.StartedAt.Equal(y.StartedAt) ||
			x.SummaryTemplate != y.SummaryTemplate || x.HasSummary != y.HasSummary ||
			x.SummaryError != y.SummaryError {
			return false
		}
	}
	return true
}

func loadSessions(root string) ([]sessionSummary, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []sessionSummary
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		s, err := openSession(dir)
		if err != nil {
			continue
		}
		// A recording without a live owner is a leftover from a crash or a
		// kill, not something still writing audio.
		if s.Manifest.Status == statusRecording && !recordingAlive(dir) {
			s.setStatus(statusInterrupted, "recording was interrupted")
		}
		sum := sessionSummary{
			Dir:        dir,
			ID:         s.Manifest.ID,
			Name:       s.Manifest.Name,
			StartedAt:  s.Manifest.StartedAt,
			DurationMs: s.Manifest.DurationMs,
			Status:     s.Manifest.Status,
			Error:      s.Manifest.Error,
			Model:      s.Manifest.Model,
		}
		if _, err := os.Stat(filepath.Join(dir, "transcript.json")); err == nil {
			sum.HasText = true
			if t, err := readTranscript(filepath.Join(dir, "transcript.json")); err == nil {
				if sum.Model == "" {
					sum.Model = t.Model
				}
				sum.Diarized = t.Diarized
				for _, seg := range t.Segments {
					if seg.Text != "" {
						sum.Snippet = seg.Text
						break
					}
				}
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "mix.opus")); err == nil {
			sum.HasAudio = true
		}
		if s.Manifest.SummaryTemplate != "" {
			sum.SummaryTemplate = s.Manifest.SummaryTemplate
		}
		if sf, err := readSummary(dir); err == nil {
			sum.HasSummary = strings.TrimSpace(sf.Text) != ""
			sum.SummaryError = sf.Error
			if sum.SummaryTemplate == "" {
				sum.SummaryTemplate = sf.Template
			}
		}
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}
