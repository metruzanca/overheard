package overheard

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type segment struct {
	Origin  string `json:"origin"`
	Speaker string `json:"speaker"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Text    string `json:"text"`
}

type sherpaResult struct {
	Text       string    `json:"text"`
	Timestamps []float64 `json:"timestamps"`
	Tokens     []string  `json:"tokens"`
}

// transcribeTrack decodes one 16 kHz mono WAV and returns timestamped
// segments. Parakeet does not produce sentence boundaries, so tokens are
// grouped by pauses and terminal punctuation.
func transcribeTrack(ctx context.Context, m modelSet, wav string, threads int) ([]segment, error) {
	if threads <= 0 {
		threads = modelThreads
	}
	cmd := exec.CommandContext(ctx, "sherpa-onnx-offline",
		"--encoder="+m.Encoder,
		"--decoder="+m.Decoder,
		"--joiner="+m.Joiner,
		"--tokens="+m.Tokens,
		"--model-type=nemo_transducer",
		"--num-threads="+fmt.Sprint(threads),
		wav,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("sherpa-onnx: %w: %s", err, strings.TrimSpace(string(out)))
	}

	var result sherpaResult
	found := false
	for _, line := range strings.Split(string(out), "\n") {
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
		return nil, fmt.Errorf("sherpa-onnx produced no recognisable result")
	}
	_ = result.Text
	return segmentsFromTokens(result.Tokens, result.Timestamps), nil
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
		if !strings.ContainsRune(".,?!;:\u2014\u2013-", r) {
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

func segmentsFromTokens(tokens []string, times []float64) []segment {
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
	prevSentenceEnd := false

	flush := func() {
		clean := strings.TrimSpace(text.String())
		if clean != "" && startMs >= 0 {
			segs = append(segs, segment{StartMs: startMs, EndMs: endMs, Text: clean})
		}
		text.Reset()
		startMs, endMs = -1, -1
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

		// Parakeet sometimes stamps a closing punctuation token at the start
		// of the following word. Keep it with the sentence it belongs to.
		if startMs >= 0 && !isPunctuationToken(tok) {
			gap := start - endMs
			if gap > segmentGapMs || (prevSentenceEnd && (gap > sentenceGapMs || startsUpper(tok))) || end-startMs > segmentMaxDuration {
				flush()
			}
		}
		if startMs < 0 {
			startMs = start
		}
		text.WriteString(tok)
		endMs = end
		trimmed := strings.TrimSpace(tok)
		prevSentenceEnd = trimmed != "" && strings.ContainsAny(trimmed[len(trimmed)-1:], ".?!")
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
			s.Speaker = speakerFor(origin)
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
