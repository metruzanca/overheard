package overheard

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// speakerIdentificationEnabled is the global feature flag for speaker
// diarization. It is off while the clustering over-identifies speakers.
// Turning it back on restores the Settings switch, CLI flags and pipeline
// step without touching the rest of the code.
const speakerIdentificationEnabled = false

// Speaker diarization runs after Stop on each 16 kHz mono track. It answers
// "who spoke when" with cluster names that are local to one track; the labels
// shown to a person are built from those clusters in diarization.go.
const (
	diarizationThreshold = 0.8
	minDurationOnSec     = 0.3
	minDurationOffSec    = 0.5

	// A token that falls just outside a diarization turn, usually because
	// clustering trims the edge of an utterance, keeps the nearby speaker.
	speakerTurnReachMs = 1500
)

// speakerTurn is one diarized span of speech on a single track.
type speakerTurn struct {
	StartMs int64
	EndMs   int64
	Cluster int
}

// diarizationSet is an installed segmentation plus embedding model.
type diarizationSet struct {
	Segmentation string
	Embedding    string
}

// diarizeCmd builds the diarization process. It is a variable so tests can
// substitute a stub for the real CLI.
var diarizeCmd = func(ctx context.Context, d diarizationSet, wav string, threads int) *exec.Cmd {
	if threads <= 0 {
		threads = modelThreads
	}
	return exec.CommandContext(ctx, "sherpa-onnx-offline-speaker-diarization",
		"--segmentation.pyannote-model="+d.Segmentation,
		"--embedding.model="+d.Embedding,
		fmt.Sprintf("--clustering.cluster-threshold=%g", diarizationThreshold),
		fmt.Sprintf("--segmentation.num-threads=%d", threads),
		fmt.Sprintf("--embedding.num-threads=%d", threads),
		fmt.Sprintf("--min-duration-on=%g", minDurationOnSec),
		fmt.Sprintf("--min-duration-off=%g", minDurationOffSec),
		wav,
	)
}

var diarizationLine = regexp.MustCompile(`^\s*([0-9]+(?:\.[0-9]+)?)\s+--\s+([0-9]+(?:\.[0-9]+)?)\s+speaker_([0-9]+)\s*$`)

// diarizeTrack segments one 16 kHz mono WAV by speaker. The process writes a
// config dump and timing chatter around the turns, so only lines matching the
// turn format are read.
func diarizeTrack(ctx context.Context, d diarizationSet, wav string, threads int) ([]speakerTurn, error) {
	return diarizeTrackWithLimit(ctx, d, wav, threads, 0)
}

func diarizeTrackWithLimit(ctx context.Context, d diarizationSet, wav string, threads int, limit int64) ([]speakerTurn, error) {
	cmd := diarizeCmd(ctx, d, wav, threads)
	if err := wrapWithLimit(cmd, limit); err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runMonitored(ctx, cmd, limit); err != nil {
		return nil, withCommandOutput(fmt.Errorf("sherpa-onnx speaker diarization: %w", err), stderr.String())
	}
	turns, err := parseDiarizationOutput(stdout.String())
	if err != nil {
		return nil, withCommandOutput(err, stderr.String())
	}
	return turns, nil
}

func parseDiarizationOutput(out string) ([]speakerTurn, error) {
	var turns []speakerTurn
	for _, line := range strings.Split(out, "\n") {
		m := diarizationLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		start, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		end, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			continue
		}
		cluster, err := strconv.Atoi(m[3])
		if err != nil {
			continue
		}
		startMs := int64(start * 1000)
		endMs := int64(end * 1000)
		if endMs <= startMs {
			continue
		}
		turns = append(turns, speakerTurn{StartMs: startMs, EndMs: endMs, Cluster: cluster})
	}
	sort.SliceStable(turns, func(i, j int) bool { return turns[i].StartMs < turns[j].StartMs })
	return turns, nil
}

// labeledTurn is a diarized turn with the display identity for this session.
type labeledTurn struct {
	StartMs int64
	EndMs   int64
	Label   string
	ID      string
}

// speakerLabeler maps a point in time to a speaker. A nil labeler means
// diarization is off and the caller should fall back to the origin label.
type speakerLabeler struct {
	turns    []labeledTurn
	offsetMs int64
}

// shifted returns a view of the labeler for a chunk that started at offsetMs
// on the track timeline.
func (l *speakerLabeler) shifted(offsetMs int64) *speakerLabeler {
	if l == nil {
		return nil
	}
	return &speakerLabeler{turns: l.turns, offsetMs: l.offsetMs + offsetMs}
}

// newSpeakerLabeler numbers clusters by first appearance. A single cluster
// keeps the historical label, Me or Them; several get a number. names carries
// renames from an earlier transcript so retrying keeps them.
func newSpeakerLabeler(origin string, turns []speakerTurn, names map[string]string) (*speakerLabeler, []speakerInfo) {
	if len(turns) == 0 {
		return nil, nil
	}
	var order []int
	seen := map[int]bool{}
	for _, t := range turns {
		if !seen[t.Cluster] {
			seen[t.Cluster] = true
			order = append(order, t.Cluster)
		}
	}
	labelByCluster := make(map[int]string, len(order))
	idByCluster := make(map[int]string, len(order))
	var speakers []speakerInfo
	for rank, cluster := range order {
		id := fmt.Sprintf("%s:%d", origin, rank)
		label := defaultSpeakerLabel(origin, rank, len(order))
		if name := strings.TrimSpace(names[id]); name != "" {
			label = name
		}
		labelByCluster[cluster] = label
		idByCluster[cluster] = id
		speakers = append(speakers, speakerInfo{ID: id, Origin: origin, Label: label})
	}

	labeled := make([]labeledTurn, 0, len(turns))
	for _, t := range turns {
		labeled = append(labeled, labeledTurn{
			StartMs: t.StartMs,
			EndMs:   t.EndMs,
			Label:   labelByCluster[t.Cluster],
			ID:      idByCluster[t.Cluster],
		})
	}
	sort.SliceStable(labeled, func(i, j int) bool { return labeled[i].StartMs < labeled[j].StartMs })
	return &speakerLabeler{turns: labeled}, speakers
}

func defaultSpeakerLabel(origin string, rank, count int) string {
	base := speakerFor(origin)
	if count <= 1 {
		return base
	}
	return fmt.Sprintf("%s %d", base, rank+1)
}

// lookup returns the speaker at ms, or the closest turn within reach when the
// point falls just outside a cluster. Empty means unknown.
func (l *speakerLabeler) lookup(ms int64) (label, id string) {
	if l == nil {
		return "", ""
	}
	return l.lookupAbs(ms + l.offsetMs)
}

func (l *speakerLabeler) lookupAbs(ms int64) (label, id string) {
	if l == nil || len(l.turns) == 0 {
		return "", ""
	}
	i := sort.Search(len(l.turns), func(i int) bool { return l.turns[i].StartMs > ms })
	best := -1
	bestDist := int64(^uint64(0) >> 1)
	for _, j := range []int{i - 1, i, i + 1} {
		if j < 0 || j >= len(l.turns) {
			continue
		}
		t := l.turns[j]
		var dist int64
		switch {
		case ms < t.StartMs:
			dist = t.StartMs - ms
		case ms > t.EndMs:
			dist = ms - t.EndMs
		default:
			dist = 0
		}
		if dist < bestDist {
			bestDist = dist
			best = j
		}
	}
	if best < 0 || bestDist > speakerTurnReachMs {
		return "", ""
	}
	return l.turns[best].Label, l.turns[best].ID
}

// speakerAt returns the cluster with the greatest overlap with [start, end].
// It is used for text-only models where token timestamps are unavailable.
func (l *speakerLabeler) speakerAt(start, end int64) (label, id string) {
	if l == nil || len(l.turns) == 0 {
		return "", ""
	}
	if end < start {
		end = start
	}
	start += l.offsetMs
	end += l.offsetMs
	var best *labeledTurn
	var bestOverlap int64
	for i := range l.turns {
		t := &l.turns[i]
		if t.StartMs >= end {
			break
		}
		overlap := min64(end, t.EndMs) - max64(start, t.StartMs)
		if overlap > bestOverlap {
			bestOverlap = overlap
			best = t
		}
	}
	if best != nil {
		return best.Label, best.ID
	}
	return l.lookupAbs((start + end) / 2)
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
