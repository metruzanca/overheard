package overheard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDiarizationOutput(t *testing.T) {
	out := `OfflineSpeakerDiarizationConfig(segmentation=...)

Started

0.318 -- 6.865 speaker_00
7.017 -- 10.747 speaker_01
13.750 -- 17.041 speaker_02
Duration : 56.861 s
Elapsed seconds: 16.870 s
Real time factor (RTF): 0.297
`
	turns, err := parseDiarizationOutput(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns: %+v", len(turns), turns)
	}
	if turns[0].StartMs != 318 || turns[0].EndMs != 6865 || turns[0].Cluster != 0 {
		t.Errorf("unexpected first turn: %+v", turns[0])
	}
	if turns[2].Cluster != 2 || turns[2].StartMs != 13750 {
		t.Errorf("unexpected last turn: %+v", turns[2])
	}
}

func TestParseDiarizationOutputIgnoresBadLines(t *testing.T) {
	turns, err := parseDiarizationOutput("2 -- 1 speaker_00\nnope\n1.0 -- 2.0 speaker_x\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 0 {
		t.Fatalf("expected no turns, got %+v", turns)
	}
}

func TestSpeakerLabelerSingleKeepsMeThem(t *testing.T) {
	labeler, speakers := newSpeakerLabeler(originMic, []speakerTurn{
		{StartMs: 0, EndMs: 1000, Cluster: 4},
		{StartMs: 2000, EndMs: 3000, Cluster: 4},
	}, nil)
	if labeler == nil || len(speakers) != 1 {
		t.Fatalf("got %+v", speakers)
	}
	if speakers[0].Label != "Me" || speakers[0].ID != "mic:0" {
		t.Errorf("unexpected speaker: %+v", speakers[0])
	}
	if label, _ := labeler.lookup(500); label != "Me" {
		t.Errorf("lookup = %q", label)
	}
}

func TestSpeakerLabelerNumbersByFirstAppearance(t *testing.T) {
	labeler, speakers := newSpeakerLabeler(originSystem, []speakerTurn{
		{StartMs: 0, EndMs: 1000, Cluster: 7},
		{StartMs: 1000, EndMs: 2000, Cluster: 2},
	}, nil)
	if len(speakers) != 2 {
		t.Fatalf("got %d speakers", len(speakers))
	}
	if speakers[0].Label != "Them 1" || speakers[0].ID != "system:0" {
		t.Errorf("first speaker = %+v", speakers[0])
	}
	if speakers[1].Label != "Them 2" || speakers[1].ID != "system:1" {
		t.Errorf("second speaker = %+v", speakers[1])
	}
	if label, id := labeler.lookup(1500); label != "Them 2" || id != "system:1" {
		t.Errorf("lookup = %q, %q", label, id)
	}
	if label, _ := labeler.lookup(6000); label != "" {
		t.Errorf("far from any turn should be unknown, got %q", label)
	}
}

func TestSpeakerLabelerKeepsNames(t *testing.T) {
	_, speakers := newSpeakerLabeler(originSystem, []speakerTurn{
		{StartMs: 0, EndMs: 1000, Cluster: 0},
	}, map[string]string{"system:0": "Alice"})
	if len(speakers) != 1 || speakers[0].Label != "Alice" {
		t.Fatalf("got %+v", speakers)
	}
}

func TestSpeakerLabelerShiftedForChunks(t *testing.T) {
	labeler, _ := newSpeakerLabeler(originMic, []speakerTurn{
		{StartMs: 0, EndMs: 1000, Cluster: 0},
		{StartMs: 2500, EndMs: 4000, Cluster: 1},
	}, nil)
	shifted := labeler.shifted(2000)
	if label, _ := shifted.lookup(500); label != "Me 2" {
		t.Errorf("chunk-local 500 ms should map to track 2500 ms, got %q", label)
	}
	if label, _ := labeler.lookup(2500); label == "" {
		t.Error("unshifted lookup should still work")
	}
}

func TestSegmentsSplitWhenSpeakerChanges(t *testing.T) {
	labeler, _ := newSpeakerLabeler(originMic, []speakerTurn{
		{StartMs: 0, EndMs: 500, Cluster: 0},
		{StartMs: 500, EndMs: 1200, Cluster: 1},
	}, nil)
	segs := segmentsFromTokens(
		[]string{" hello", " there", " hi", " you"},
		[]float64{0.0, 0.3, 0.7, 0.9},
		labeler,
	)
	if len(segs) != 2 {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	if segs[0].Speaker != "Me 1" || segs[0].SpeakerID != "mic:0" {
		t.Errorf("first segment = %+v", segs[0])
	}
	if segs[1].Speaker != "Me 2" || segs[1].SpeakerID != "mic:1" {
		t.Errorf("second segment = %+v", segs[1])
	}
}

func TestSegmentsFromTextAssignsByOverlap(t *testing.T) {
	labeler, _ := newSpeakerLabeler(originSystem, []speakerTurn{
		{StartMs: 0, EndMs: 900, Cluster: 0},
		{StartMs: 1000, EndMs: 2000, Cluster: 1},
	}, nil)
	segs := segmentsFromText("First sentence. Second sentence.", 2000, labeler)
	if len(segs) != 2 {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	if segs[0].Speaker != "Them 1" || segs[1].Speaker != "Them 2" {
		t.Errorf("unexpected speakers: %+v", segs)
	}
}

func TestRenameSpeakerUpdatesTranscriptAndMarkdown(t *testing.T) {
	dir := t.TempDir()
	tf := transcriptFile{
		Schema:   transcriptSchema,
		Speakers: []speakerInfo{{ID: "system:0", Origin: originSystem, Label: "Them 1"}},
		Segments: []segment{{Origin: originSystem, Speaker: "Them 1", SpeakerID: "system:0", StartMs: 1000, EndMs: 2000, Text: "hello"}},
	}
	if err := writeTranscript(dir, tf); err != nil {
		t.Fatal(err)
	}
	if err := renameSpeaker(dir, "system:0", "Alice"); err != nil {
		t.Fatal(err)
	}
	got, err := readTranscript(filepath.Join(dir, "transcript.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got.Speakers[0].Label != "Alice" || got.Segments[0].Speaker != "Alice" {
		t.Errorf("rename did not stick: %+v", got)
	}
	md, err := os.ReadFile(filepath.Join(dir, "transcript.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "**Alice**") {
		t.Errorf("markdown missing renamed speaker: %s", md)
	}
	if err := renameSpeaker(dir, "system:0", ""); err != nil {
		t.Fatal(err)
	}
	reset, err := readTranscript(filepath.Join(dir, "transcript.json"))
	if err != nil {
		t.Fatal(err)
	}
	if reset.Speakers[0].Label != "Them" {
		t.Errorf("empty name should reset to Them, got %q", reset.Speakers[0].Label)
	}
}

func TestRenameSpeakerRejectsUnknownAndLongNames(t *testing.T) {
	dir := t.TempDir()
	tf := transcriptFile{
		Schema:   transcriptSchema,
		Speakers: []speakerInfo{{ID: "mic:0", Origin: originMic, Label: "Me"}},
	}
	if err := writeTranscript(dir, tf); err != nil {
		t.Fatal(err)
	}
	if err := renameSpeaker(dir, "system:9", "nobody"); err == nil {
		t.Error("expected unknown speaker error")
	}
	if err := renameSpeaker(dir, "mic:0", strings.Repeat("x", maxSpeakerLabelRunes+1)); err == nil {
		t.Error("expected long name error")
	}
}

func TestSpeakerLabelsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	tf := transcriptFile{
		Schema:   transcriptSchema,
		Speakers: []speakerInfo{{ID: "mic:0", Origin: originMic, Label: "Bob"}},
	}
	if err := writeTranscript(dir, tf); err != nil {
		t.Fatal(err)
	}
	names := speakerLabels(dir)
	if names["mic:0"] != "Bob" {
		t.Errorf("speakerLabels = %+v", names)
	}
}

func TestRenameSessionSpeakerRejectsOutsideRoot(t *testing.T) {
	a := New(t.TempDir(), t.TempDir())
	if err := a.renameSessionSpeaker(t.TempDir(), "mic:0", "Bob"); err == nil {
		t.Error("expected an error for a directory outside the sessions root")
	}
}

func TestLoadSessionsReportsDiarized(t *testing.T) {
	root := t.TempDir()
	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	s.setStatus(statusDone, "")
	if err := writeTranscript(s.Dir, transcriptFile{
		Schema:   transcriptSchema,
		Diarized: true,
		Segments: []segment{{Speaker: "Them 1", StartMs: 0, EndMs: 1000, Text: "hello"}},
	}); err != nil {
		t.Fatal(err)
	}
	sums, err := loadSessions(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 || !sums[0].Diarized {
		t.Fatalf("expected a diarized summary, got %+v", sums)
	}
}

func TestSpeakerIdentificationFeatureFlagDisablesFeature(t *testing.T) {
	if speakerIdentificationEnabled {
		t.Skip("feature flag is on")
	}
	if (settings{Diarize: true}).diarizationEnabled() {
		t.Error("saved setting should be ignored while the feature flag is off")
	}
	a := New(t.TempDir(), t.TempDir())
	a.mu.Lock()
	a.cfg.Diarize = true
	a.mu.Unlock()
	if st := a.Status(); st.Diarize {
		t.Error("status should report diarization off")
	}
	if err := a.setDiarization(true); err == nil {
		t.Error("turning diarization on should be refused")
	}
	if err := a.applyDiarizeFlag(true); err == nil {
		t.Error("--diarize should be refused")
	}
	if setup := a.decodeSetupFor(modelSet{}, nil); setup.Diarizer != nil || setup.DiarizeWarning != "" {
		t.Errorf("decode setup should skip diarization: %+v", setup)
	}
	if view := a.modelsView(); view.Diarization.Enabled {
		t.Error("models view should report diarization off")
	}
}

func TestTranscriptSpeakerNamesDropWhenDiarizationOff(t *testing.T) {
	diarizedDir := t.TempDir()
	if err := writeTranscript(diarizedDir, transcriptFile{
		Schema:   transcriptSchema,
		Diarized: true,
		Speakers: []speakerInfo{{ID: "mic:0", Origin: originMic, Label: "Bob"}},
	}); err != nil {
		t.Fatal(err)
	}
	s := &session{Dir: diarizedDir}
	if got := transcriptSpeakerNames(s, decodeSetup{}); got != nil {
		t.Errorf("identified names should be dropped without a diarizer: %+v", got)
	}
	got := transcriptSpeakerNames(s, decodeSetup{Diarizer: &diarizationSet{}})
	if got["mic:0"] != "Bob" {
		t.Errorf("names should survive with a diarizer: %+v", got)
	}

	plainDir := t.TempDir()
	if err := writeTranscript(plainDir, transcriptFile{
		Schema:   transcriptSchema,
		Speakers: []speakerInfo{{ID: "mic:0", Origin: originMic, Label: "Alice"}},
	}); err != nil {
		t.Fatal(err)
	}
	plain := &session{Dir: plainDir}
	if got := transcriptSpeakerNames(plain, decodeSetup{}); got["mic:0"] != "Alice" {
		t.Errorf("rename of Me should survive without a diarizer: %+v", got)
	}
}

func TestCompleteSpeakersAddsOriginDefaults(t *testing.T) {
	byOrigin := map[string][]segment{
		originMic:    {{Text: "one"}},
		originSystem: {{Text: "two"}},
	}
	speakers := completeSpeakers(nil, byOrigin, map[string]string{"mic:0": "Bob"})
	if len(speakers) != 2 {
		t.Fatalf("got %d speakers: %+v", len(speakers), speakers)
	}
	if speakers[0].ID != "mic:0" || speakers[0].Label != "Bob" {
		t.Errorf("first speaker = %+v", speakers[0])
	}
	if byOrigin[originMic][0].SpeakerID != "mic:0" || byOrigin[originMic][0].Speaker != "Bob" {
		t.Errorf("mic segment = %+v", byOrigin[originMic][0])
	}
	if byOrigin[originSystem][0].Speaker != "Them" {
		t.Errorf("system segment = %+v", byOrigin[originSystem][0])
	}
}
