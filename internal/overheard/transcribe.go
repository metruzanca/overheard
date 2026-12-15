package overheard

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type segment struct {
	Origin    string `json:"origin"`
	Speaker   string `json:"speaker"`
	SpeakerID string `json:"speaker_id,omitempty"`
	StartMs   int64  `json:"start_ms"`
	EndMs     int64  `json:"end_ms"`
	Text      string `json:"text"`
}

type sherpaResult struct {
	Text       string    `json:"text"`
	Timestamps []float64 `json:"timestamps"`
	Tokens     []string  `json:"tokens"`
}

// sherpaCmd builds the decoder process. It is a variable so tests can
// substitute a stub for the real CLI.
var sherpaCmd = func(ctx context.Context, m modelSet, wav string, threads int) *exec.Cmd {
	return m.command(ctx, wav, threads)
}

// transcribeTrack decodes one 16 kHz mono WAV and returns timestamped
// segments. Parakeet does not produce sentence boundaries, so tokens are
// grouped by pauses and terminal punctuation. When labeler is non-nil,
// segments also break at speaker changes.
func transcribeTrack(ctx context.Context, m modelSet, wav string, threads int, labeler *speakerLabeler) ([]segment, error) {
	return transcribeTrackWithLimit(ctx, m, wav, threads, labeler, 0)
}

// transcribeTrackChunks splits one track into bounded chunks, decodes them
// one at a time under a memory cap and returns segments on the track's
// timeline. Chunking bounds both model memory and the input length the
// acoustic model can represent.
func transcribeTrackChunks(ctx context.Context, m modelSet, wav string, threads int, labeler *speakerLabeler, limit, chunkMs int64, progress func(done, total int)) ([]segment, error) {
	dir, err := os.MkdirTemp(filepath.Dir(wav), "chunks-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	chunks, err := splitWAVChunks(wav, dir, chunkMs)
	if err != nil {
		return nil, err
	}
	var all []segment
	for i, ch := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if progress != nil {
			progress(i, len(chunks))
		}
		lbl := labeler.shifted(ch.StartMs)
		segs, err := transcribeTrackWithLimit(ctx, m, ch.Wav, threads, lbl, limit)
		_ = os.Remove(ch.Wav)
		if err != nil {
			return nil, fmt.Errorf("chunk %d/%d (%d-%d ms): %w", i+1, len(chunks), ch.StartMs, ch.EndMs, err)
		}
		for j := range segs {
			segs[j].StartMs += ch.StartMs
			segs[j].EndMs += ch.StartMs
		}
		all = append(all, segs...)
	}
	if progress != nil {
		progress(len(chunks), len(chunks))
	}
	return all, nil
}

func transcribeTrackWithLimit(ctx context.Context, m modelSet, wav string, threads int, labeler *speakerLabeler, limit int64) ([]segment, error) {
	if threads <= 0 {
		threads = modelThreads
	}
	cmd := sherpaCmd(ctx, m, wav, threads)
	if err := wrapWithLimit(cmd, limit); err != nil {
		return nil, err
	}

	// sherpa-onnx writes the JSON result to stdout and its config and timing
	// chatter to stderr. Keep the streams apart: merging them into one pipe
	// lets stderr land in the middle of the JSON once the result outgrows a
	// single pipe write, which corrupts it.
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runMonitored(ctx, cmd, limit); err != nil {
		return nil, withCommandOutput(fmt.Errorf("sherpa-onnx: %w", err), stderr.String())
	}

	var result sherpaResult
	found := false
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r sherpaResult
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			continue
		}
		result = r
		found = true
	}
	if !found {
		return nil, withCommandOutput(fmt.Errorf("sherpa-onnx produced no recognisable result"), stderr.String())
	}
	segs := segmentsFromTokens(result.Tokens, result.Timestamps, labeler)
	if len(segs) == 0 && strings.TrimSpace(result.Text) != "" {
		// SenseVoice and some other models return text without token
		// timestamps. Split it into sentences and spread them over the track.
		segs = segmentsFromText(result.Text, wavDurationMs(wav), labeler)
	}
	return segs, nil
}

// wavDurationMs reads the data chunk size of a 16 kHz mono s16 WAV.
func wavDurationMs(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0
	}
	for {
		var chunk [8]byte
		if _, err := io.ReadFull(f, chunk[:]); err != nil {
			return 0
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:8]))
		if string(chunk[0:4]) == "data" {
			return size * 1000 / (16000 * 2)
		}
		if _, err := f.Seek(size+size%2, io.SeekCurrent); err != nil {
			return 0
		}
	}
}

// segmentsFromText is the fallback for models that do not report token
// timestamps. Sentences are sized proportionally by character count.
func segmentsFromText(text string, durationMs int64, labeler *speakerLabeler) []segment {
	parts := splitSentences(text)
	total := 0
	for _, p := range parts {
		total += utf8.RuneCountInString(p)
	}
	if total == 0 {
		return nil
	}
	if durationMs <= 0 {
		durationMs = int64(total) * 60
	}
	var segs []segment
	var start int64
	for i, p := range parts {
		n := utf8.RuneCountInString(p)
		end := start + int64(float64(durationMs)*float64(n)/float64(total))
		if i == len(parts)-1 {
			end = durationMs
		}
		speaker, id := "", ""
		if labeler != nil {
			speaker, id = labeler.speakerAt(start, end)
		}
		segs = append(segs, segment{StartMs: start, EndMs: end, Text: p, Speaker: speaker, SpeakerID: id})
		start = end
	}
	return segs
}

func splitSentences(text string) []string {
	var out []string
	var b strings.Builder
	for _, r := range text {
		b.WriteRune(r)
		if strings.ContainsRune(".!?。！？\n", r) {
			if s := strings.TrimSpace(b.String()); s != "" {
				out = append(out, s)
			}
			b.Reset()
		}
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// withCommandOutput appends the tail of a process's stderr so a failure can
// explain itself without flooding the UI with the whole config dump.
func withCommandOutput(err error, out string) error {
	out = strings.TrimSpace(out)
	const maxTail = 600
	if len(out) > maxTail {
		out = "..." + out[len(out)-maxTail:]
	}
	if out == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, out)
}

const (
	segmentGapMs        = 800
	sentenceGapMs       = 250
	segmentMaxDuration  = 30_000
	tokenFallbackLenMs  = 120
	lastTokenTrailingMs = 400
)

func isPunctuationToken(tok string) bool {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" {
		return false
	}
	for _, r := range trimmed {
		if !strings.ContainsRune(".,?!;:\u2014\u2013-。！？、；：…", r) {
			return false
		}
	}
	return true
}

func startsUpper(tok string) bool {
	trimmed := strings.TrimSpace(tok)
	if trimmed == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(trimmed)
	return unicode.IsUpper(r) || unicode.IsDigit(r)
}

func estimateTokenMs(tok string) int64 {
	n := utf8.RuneCountInString(strings.TrimSpace(tok))
	ms := int64(45*n) + 50
	if ms < tokenFallbackLenMs {
		ms = tokenFallbackLenMs
	}
	if ms > 500 {
		ms = 500
	}
	return ms
}

func segmentsFromTokens(tokens []string, times []float64, labeler *speakerLabeler) []segment {
	n := len(tokens)
	if len(times) < n {
		n = len(times)
	}
	if n == 0 {
		return nil
	}

	var segs []segment
	var text strings.Builder
	var startMs, endMs int64 = -1, -1
	var speaker, speakerID string
	prevSentenceEnd := false

	flush := func() {
		clean := strings.TrimSpace(text.String())
		if clean != "" && startMs >= 0 {
			segs = append(segs, segment{StartMs: startMs, EndMs: endMs, Text: clean, Speaker: speaker, SpeakerID: speakerID})
		}
		text.Reset()
		startMs, endMs = -1, -1
		speaker, speakerID = "", ""
	}

	for i := 0; i < n; i++ {
		start := int64(times[i] * 1000)
		tok := tokens[i]
		// Parakeet reports token start times only. Estimate how long the
		// token itself lasts so pauses between utterances are visible
		// instead of being swallowed by the next token's start.
		end := start + estimateTokenMs(tok)
		if i+1 < n {
			if next := int64(times[i+1] * 1000); next > start && next < end {
				end = next
			}
		} else {
			end += lastTokenTrailingMs
		}

		tokSpeaker, tokSpeakerID := "", ""
		if labeler != nil {
			tokSpeaker, tokSpeakerID = labeler.lookup(start)
		}

		// Parakeet sometimes stamps a closing punctuation token at the start
		// of the following word. Keep it with the sentence it belongs to.
		if startMs >= 0 && !isPunctuationToken(tok) {
			gap := start - endMs
			speakerChanged := tokSpeaker != "" && speaker != "" && tokSpeaker != speaker
			if gap > segmentGapMs || (prevSentenceEnd && (gap > sentenceGapMs || startsUpper(tok))) || end-startMs > segmentMaxDuration || speakerChanged {
				flush()
			}
		}
		if startMs < 0 {
			startMs = start
		}
		if speaker == "" && tokSpeaker != "" {
			speaker, speakerID = tokSpeaker, tokSpeakerID
		}
		text.WriteString(tok)
		endMs = end
		trimmed := strings.TrimSpace(tok)
		prevSentenceEnd = trimmed != "" && strings.ContainsAny(trimmed[len(trimmed)-1:], ".?!。！？")
	}
	flush()
	return segs
}

// mergeSegments orders segments from all tracks into one conversation.
func mergeSegments(byOrigin map[string][]segment) []segment {
	var all []segment
	for _, origin := range origins {
		for _, s := range byOrigin[origin] {
			s.Origin = origin
			if s.Speaker == "" {
				s.Speaker = speakerFor(origin)
			}
			all = append(all, s)
		}
	}
	// Stable sort keeps mic before system when both start at the same moment.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].StartMs != all[j].StartMs {
			return all[i].StartMs < all[j].StartMs
		}
		return originRank(all[i].Origin) < originRank(all[j].Origin)
	})
	return all
}

func originRank(origin string) int {
	if origin == originMic {
		return 0
	}
	return 1
}

func trackPath(dir, origin string) string {
	return filepath.Join(dir, origin+".opus")
}
