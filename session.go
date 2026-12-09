package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const transcriptSchema = 1

const (
	statusRecording    = "recording"
	statusFinalizing   = "finalizing"
	statusTranscribing = "transcribing"
	statusDone         = "done"
	statusFailed       = "failed"
	statusPending      = "pending"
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
	DeviceID   int    `json:"device_id"`
	StartMs    int64  `json:"start_ms"`
	DurationMs int64  `json:"duration_ms"`
}

type sessionManifest struct {
	Schema     int               `json:"schema"`
	ID         string            `json:"id"`
	StartedAt  time.Time         `json:"started_at"`
	EndedAt    *time.Time        `json:"ended_at,omitempty"`
	Status     string            `json:"status"`
	Error      string            `json:"error,omitempty"`
	Model      string            `json:"model,omitempty"`
	DurationMs int64             `json:"duration_ms"`
	Parts      []partMeta        `json:"parts"`
	Tracks     map[string]string `json:"tracks,omitempty"`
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
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return nil, err
		}
		dir = filepath.Join(root, fmt.Sprintf("%s-%d", id, n))
		id = fmt.Sprintf("%s-%d", now.Format("20060102-150405"), n)
	}
	if err := os.MkdirAll(filepath.Join(dir, "parts"), 0o755); err != nil {
		return nil, err
	}
	s := &session{Dir: dir, Manifest: sessionManifest{
		Schema:    transcriptSchema,
		ID:        id,
		StartedAt: now,
		Status:    statusRecording,
		Model:     modelName,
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

func (s *session) setParts(parts []*part) {
	s.mu.Lock()
	defer s.mu.Unlock()
	metas := make([]partMeta, 0, len(parts))
	for _, p := range parts {
		metas = append(metas, partMeta{
			Index:      p.Index,
			Origin:     p.Origin,
			Device:     p.Device.Name,
			DeviceID:   p.Device.ID,
			StartMs:    p.StartMs,
			DurationMs: p.DurationMs,
		})
	}
	s.Manifest.Parts = metas
	var end int64
	for _, p := range metas {
		if p.StartMs+p.DurationMs > end {
			end = p.StartMs + p.DurationMs
		}
	}
	s.Manifest.DurationMs = end
	_ = s.saveLocked()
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

func (s *session) partsFor(origin string) []partMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []partMeta
	for _, p := range s.Manifest.Parts {
		if p.Origin == origin {
			out = append(out, p)
		}
	}
	return out
}

// sessionSummary is what the browser lists.
type sessionSummary struct {
	Dir        string
	ID         string
	StartedAt  time.Time
	DurationMs int64
	Status     string
	Error      string
	Snippet    string
	HasAudio   bool
	HasText    bool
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
		sum := sessionSummary{
			Dir:        dir,
			ID:         s.Manifest.ID,
			StartedAt:  s.Manifest.StartedAt,
			DurationMs: s.Manifest.DurationMs,
			Status:     s.Manifest.Status,
			Error:      s.Manifest.Error,
		}
		if _, err := os.Stat(filepath.Join(dir, "transcript.json")); err == nil {
			sum.HasText = true
			if t, err := readTranscript(filepath.Join(dir, "transcript.json")); err == nil {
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
		out = append(out, sum)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, nil
}
