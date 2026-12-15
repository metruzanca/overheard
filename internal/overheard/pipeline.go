package overheard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
func finalizeAudio(ctx context.Context, s *session, parts []*part, reduceEcho bool, progress progressFunc) error {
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
		if _, err := assembleTrack(po, trackPath(s.Dir, origin)); err != nil {
			return failSession(s, fmt.Errorf("assemble %s track: %w", origin, err))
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
		err := mixTracks(trackPath(s.Dir, originMic), trackPath(s.Dir, originSystem), filepath.Join(s.Dir, "mix.opus"), reduceEcho)
		if err != nil && reduceEcho {
			// An old or minimal ffmpeg may lack anlms. Keep the recording.
			logf("echo-reduced mix failed: %v; retrying without echo reduction", err)
			err = mixTracks(trackPath(s.Dir, originMic), trackPath(s.Dir, originSystem), filepath.Join(s.Dir, "mix.opus"), false)
		}
		if err != nil {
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

// decodeSetup groups everything transcription needs: the speech model and,
// when speaker identification is on, the installed diarization models.
type decodeSetup struct {
	Model          modelSet
	Diarizer       *diarizationSet
	DiarizeWarning string
	EchoReduction  bool
}

// finalizeSession archives the audio and then transcribes it.
func finalizeSession(ctx context.Context, s *session, parts []*part, setup decodeSetup, progress progressFunc) error {
	if err := finalizeAudio(ctx, s, parts, setup.EchoReduction, progress); err != nil {
		return err
	}
	return transcribeSession(ctx, s, setup, progress)
}

// transcribeSession decodes the archived tracks and writes the transcript. It
// is also the retry path for sessions whose transcription failed or was
// interrupted.
func transcribeSession(ctx context.Context, s *session, setup decodeSetup, progress progressFunc) error {
	m := setup.Model
	s.setStatus(statusTranscribing, "")
	s.setModel(m.Spec.ID)
	work := workDir(s.Dir)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return failSession(s, err)
	}
	defer os.RemoveAll(work)

	names := transcriptSpeakerNames(s, setup)
	byOrigin := make(map[string][]segment)
	var speakers []speakerInfo
	var warnings []string
	diarized := false
	if setup.DiarizeWarning != "" {
		warnings = append(warnings, setup.DiarizeWarning)
	}

	asrPaths := make(map[string]string, len(origins))
	for _, origin := range origins {
		audio := trackPath(s.Dir, origin)
		if !fileExists(audio) {
			continue
		}
		asr := filepath.Join(work, origin+"-16k.wav")
		if err := makeASRWav(audio, asr); err != nil {
			return failSession(s, fmt.Errorf("prepare %s audio: %w", origin, err))
		}
		asrPaths[origin] = asr
	}

	if setup.EchoReduction {
		micASR, hasMic := asrPaths[originMic]
		sysASR, hasSys := asrPaths[originSystem]
		if hasMic && hasSys {
			report(progress, 0.08, "Reducing microphone echo")
			clean := filepath.Join(work, originMic+"-clean-16k.wav")
			if err := reduceEcho(micASR, sysASR, clean); err != nil {
				warnings = append(warnings, "Echo reduction was skipped: "+err.Error())
			} else {
				asrPaths[originMic] = clean
			}
		}
	}

	budget := recognitionBudgetFor(m)
	logf("transcription budget: %d MiB, %d s chunks, %d threads",
		budget.LimitBytes>>20, budget.ChunkMs/1000, budget.Threads)
	for i, origin := range origins {
		asr, ok := asrPaths[origin]
		if !ok {
			continue
		}
		base := 0.1 + 0.8*float64(i)/float64(len(origins))
		span := 0.8 / float64(len(origins))

		var labeler *speakerLabeler
		if setup.Diarizer != nil {
			report(progress, base, "Identifying speakers on "+origin)
			turns, err := diarizeTrackWithLimit(ctx, *setup.Diarizer, asr, budget.Threads, budget.LimitBytes)
			if err != nil {
				if ctx.Err() != nil {
					return failSession(s, ctx.Err())
				}
				warnings = append(warnings, fmt.Sprintf("Speaker identification on the %s track failed: %v", origin, err))
			} else {
				diarized = true
				var originSpeakers []speakerInfo
				labeler, originSpeakers = newSpeakerLabeler(origin, turns, names)
				speakers = append(speakers, originSpeakers...)
			}
		}

		report(progress, base, "Transcribing "+origin)
		segs, err := transcribeTrackChunks(ctx, m, asr, budget.Threads, labeler, budget.LimitBytes, budget.ChunkMs,
			func(done, total int) {
				if total == 0 {
					return
				}
				frac := base + span*float64(done)/float64(total)
				report(progress, frac, fmt.Sprintf("Transcribing %s, %d%%", origin, 100*done/total))
			})
		if err != nil {
			return failSession(s, fmt.Errorf("transcribe %s: %w", origin, err))
		}
		byOrigin[origin] = segs
		report(progress, base+span, "Transcribed "+origin)
	}

	s.mu.Lock()
	started := s.Manifest.StartedAt
	ended := started.Add(time.Duration(s.Manifest.DurationMs) * time.Millisecond)
	if s.Manifest.EndedAt != nil {
		ended = *s.Manifest.EndedAt
	}
	speakers = completeSpeakers(speakers, byOrigin, names)
	tf := transcriptFile{
		Schema:     transcriptSchema,
		SessionID:  s.Manifest.ID,
		StartedAt:  started,
		EndedAt:    ended,
		DurationMs: s.Manifest.DurationMs,
		Model:      m.Spec.ID,
		Speakers:   speakers,
		Warnings:   warnings,
		Diarized:   diarized,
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

// transcriptSpeakerNames keeps per-session speaker renames. Re-transcribing
// with speaker identification off drops names from an identified transcript,
// but keeps renames of the plain Me and Them origin labels so they remain
// editable when the feature is off.
func transcriptSpeakerNames(s *session, setup decodeSetup) map[string]string {
	if setup.Diarizer != nil {
		return speakerLabels(s.Dir)
	}
	t, err := readTranscript(filepath.Join(s.Dir, "transcript.json"))
	if err != nil || t.Diarized {
		return nil
	}
	names := make(map[string]string, len(t.Speakers))
	for _, sp := range t.Speakers {
		if sp.ID == originMic+":0" || sp.ID == originSystem+":0" {
			names[sp.ID] = sp.Label
		}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// completeSpeakers gives a track a default identity when diarization was off
// or found no turns, so Me and Them are still renameable.
func completeSpeakers(speakers []speakerInfo, byOrigin map[string][]segment, names map[string]string) []speakerInfo {
	have := make(map[string]bool, len(speakers))
	for _, s := range speakers {
		have[s.Origin] = true
	}
	for _, origin := range origins {
		segs, ok := byOrigin[origin]
		if !ok || have[origin] {
			continue
		}
		id := origin + ":0"
		label := speakerFor(origin)
		if name := strings.TrimSpace(names[id]); name != "" {
			label = name
		}
		speakers = append(speakers, speakerInfo{ID: id, Origin: origin, Label: label})
		for i := range segs {
			if segs[i].Speaker == "" {
				segs[i].Speaker = label
				segs[i].SpeakerID = id
			}
		}
	}
	return speakers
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
