package overheard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

type progressFunc func(frac float64, msg string)

func report(p progressFunc, frac float64, msg string) {
	if p != nil {
		p(frac, msg)
	}
}

// finalizeAudio turns the recorded parts into archived tracks and a playback
// mix. It does not transcribe, so it can run quickly when the app quits.
func finalizeAudio(ctx context.Context, s *session, parts []*part, progress progressFunc) error {
	s.setParts(parts)
	now := time.Now()
	s.mu.Lock()
	s.Manifest.EndedAt = &now
	s.Manifest.Status = statusFinalizing
	s.Manifest.Error = ""
	_ = s.saveLocked()
	s.mu.Unlock()

	if err := os.MkdirAll(workDir(s.Dir), 0o755); err != nil {
		return failSession(s, err)
	}
	defer os.RemoveAll(workDir(s.Dir))

	report(progress, 0.02, "Assembling tracks")
	archived := 0
	for i, origin := range origins {
		po := filterParts(parts, origin)
		if len(po) == 0 {
			continue
		}
		wav := filepath.Join(workDir(s.Dir), origin+".wav")
		if _, err := writeTimeline(po, wav); err != nil {
			return failSession(s, fmt.Errorf("assemble %s track: %w", origin, err))
		}
		if err := encodeOpus(wav, trackPath(s.Dir, origin)); err != nil {
			return failSession(s, fmt.Errorf("encode %s track: %w", origin, err))
		}
		s.setTrack(origin, origin+".opus")
		archived++
		report(progress, 0.15+0.25*float64(i+1), "Archiving "+origin)
	}
	if archived == 0 {
		return failSession(s, fmt.Errorf("no audio was recorded"))
	}

	if archived == 2 {
		report(progress, 0.7, "Mixing")
		if err := mixTracks(trackPath(s.Dir, originMic), trackPath(s.Dir, originSystem), filepath.Join(s.Dir, "mix.opus")); err != nil {
			return failSession(s, fmt.Errorf("mix tracks: %w", err))
		}
	} else {
		for _, origin := range origins {
			if p := trackPath(s.Dir, origin); fileExists(p) {
				_ = copyTrack(p, filepath.Join(s.Dir, "mix.opus"))
				break
			}
		}
	}

	// Archived audio is now the source of truth; raw parts can go.
	_ = os.RemoveAll(filepath.Join(s.Dir, "parts"))
	report(progress, 1, "Audio saved")
	return nil
}

// finalizeSession archives the audio and then transcribes it.
func finalizeSession(ctx context.Context, s *session, parts []*part, m modelSet, progress progressFunc) error {
	if err := finalizeAudio(ctx, s, parts, progress); err != nil {
		return err
	}
	return transcribeSession(ctx, s, m, progress)
}

// transcribeSession decodes the archived tracks and writes the transcript. It
// is also the retry path for sessions whose transcription failed or was
// interrupted.
func transcribeSession(ctx context.Context, s *session, m modelSet, progress progressFunc) error {
	s.setStatus(statusTranscribing, "")
	s.setModel(m.Spec.ID)
	work := workDir(s.Dir)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return failSession(s, err)
	}
	defer os.RemoveAll(work)

	byOrigin := make(map[string][]segment)
	for i, origin := range origins {
		audio := trackPath(s.Dir, origin)
		if !fileExists(audio) {
			continue
		}
		report(progress, 0.1+0.8*float64(i)/float64(len(origins)), "Transcribing "+origin)
		asr := filepath.Join(work, origin+"-16k.wav")
		if err := makeASRWav(audio, asr); err != nil {
			return failSession(s, fmt.Errorf("prepare %s audio: %w", origin, err))
		}
		segs, err := transcribeTrack(ctx, m, asr, modelThreads)
		if err != nil {
			return failSession(s, fmt.Errorf("transcribe %s: %w", origin, err))
		}
		byOrigin[origin] = segs
		report(progress, 0.1+0.8*float64(i+1)/float64(len(origins)), "Transcribed "+origin)
	}

	s.mu.Lock()
	started := s.Manifest.StartedAt
	ended := started.Add(time.Duration(s.Manifest.DurationMs) * time.Millisecond)
	if s.Manifest.EndedAt != nil {
		ended = *s.Manifest.EndedAt
	}
	tf := transcriptFile{
		Schema:     transcriptSchema,
		SessionID:  s.Manifest.ID,
		StartedAt:  started,
		EndedAt:    ended,
		DurationMs: s.Manifest.DurationMs,
		Model:      m.Spec.ID,
		Segments:   mergeSegments(byOrigin),
	}
	for _, origin := range origins {
		audio := trackPath(s.Dir, origin)
		entry := trackInfo{Origin: origin, Speaker: speakerFor(origin), Devices: devicesFor(s.partsForLocked(origin))}
		if fileExists(audio) {
			entry.Audio = filepath.Base(audio)
		}
		tf.Tracks = append(tf.Tracks, entry)
	}
	s.mu.Unlock()

	report(progress, 0.95, "Writing transcript")
	if err := writeTranscript(s.Dir, tf); err != nil {
		return failSession(s, err)
	}
	s.mu.Lock()
	s.Manifest.Status = statusDone
	s.Manifest.Error = ""
	_ = s.saveLocked()
	s.mu.Unlock()
	report(progress, 1, "Done")
	return nil
}

func (s *session) partsForLocked(origin string) []partMeta {
	var out []partMeta
	for _, p := range s.Manifest.Parts {
		if p.Origin == origin {
			out = append(out, p)
		}
	}
	return out
}

func failSession(s *session, err error) error {
	s.mu.Lock()
	id := s.Manifest.ID
	s.Manifest.Status = statusFailed
	s.Manifest.Error = err.Error()
	_ = s.saveLocked()
	s.mu.Unlock()
	logf("session %s: %v", id, err)
	return err
}

func filterParts(parts []*part, origin string) []*part {
	var out []*part
	for _, p := range parts {
		if p.Origin == origin {
			out = append(out, p)
		}
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Size() > 0
}
