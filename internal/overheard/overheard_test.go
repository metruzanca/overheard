package overheard

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSegmentsFromTokensSplitsOnPauses(t *testing.T) {
	tokens := []string{" Hello", ",", " world", ".", " Next", " sentence", "."}
	times := []float64{0.0, 0.2, 0.4, 0.6, 1.8, 2.0, 2.2}

	segs := segmentsFromTokens(tokens, times, nil)
	if len(segs) != 2 {
		t.Fatalf("got %d segments, want 2: %+v", len(segs), segs)
	}
	if segs[0].Text != "Hello, world." {
		t.Errorf("first segment %q", segs[0].Text)
	}
	if segs[1].Text != "Next sentence." {
		t.Errorf("second segment %q", segs[1].Text)
	}
	if segs[0].StartMs != 0 || segs[1].StartMs != 1800 {
		t.Errorf("unexpected starts: %d, %d", segs[0].StartMs, segs[1].StartMs)
	}
}

func TestSegmentsFromTokensKeepsSubwords(t *testing.T) {
	tokens := []string{" We", "ll", ",", " I", " don", "'", "t", " know", "."}
	times := []float64{0, 0.1, 0.2, 0.3, 0.4, 0.45, 0.5, 0.6, 0.7}
	segs := segmentsFromTokens(tokens, times, nil)
	if len(segs) != 1 {
		t.Fatalf("got %d segments, want 1", len(segs))
	}
	if segs[0].Text != "Well, I don't know." {
		t.Errorf("got %q", segs[0].Text)
	}
}

func TestMergeSegmentsLabelsAndOrder(t *testing.T) {
	got := mergeSegments(map[string][]segment{
		originSystem: {{StartMs: 2000, EndMs: 3000, Text: "them"}},
		originMic:    {{StartMs: 1000, EndMs: 1500, Text: "me"}},
	})
	if len(got) != 2 {
		t.Fatalf("got %d segments", len(got))
	}
	if got[0].Speaker != "Me" || got[0].Text != "me" {
		t.Errorf("first = %+v", got[0])
	}
	if got[1].Speaker != "Them" || got[1].Text != "them" {
		t.Errorf("second = %+v", got[1])
	}
}

func oggPage(granule int64, body []byte) []byte {
	hdr := make([]byte, 27)
	copy(hdr[0:4], "OggS")
	binary.LittleEndian.PutUint64(hdr[6:14], uint64(granule))
	hdr[26] = 1
	if len(body) > 255 {
		panic("test page body too large")
	}
	page := append(hdr, byte(len(body)))
	return append(page, body...)
}

func opusHead(preskip uint16) []byte {
	body := make([]byte, 19)
	copy(body[0:8], "OpusHead")
	body[8] = 1
	body[9] = 2
	binary.LittleEndian.PutUint16(body[10:12], preskip)
	return body
}

func TestOggDurationTrustsCompletePages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "part.ogg")
	// 48 kHz Opus with 312 samples of preskip. One second of audio plus a
	// truncated trailing page that a crash could leave behind.
	data := append(oggPage(0, opusHead(312)), oggPage(48000+312, make([]byte, 100))...)
	truncated := oggPage(2*48000+312, make([]byte, 100))
	data = append(data, truncated[:len(truncated)-10]...)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := oggDurationMs(path); got != 1000 {
		t.Errorf("duration = %d ms, want 1000", got)
	}
}

func TestSessionPersistsPartsBeforeStop(t *testing.T) {
	root := t.TempDir()
	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	meta := partMeta{Index: 0, Origin: originMic, Device: "mic.one", StartMs: 0, File: "000-mic.ogg"}
	s.upsertPart(meta)
	meta.DurationMs = 1500
	s.upsertPart(meta)

	reopened, err := openSession(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.Manifest.Parts) != 1 {
		t.Fatalf("parts = %+v", reopened.Manifest.Parts)
	}
	got := reopened.Manifest.Parts[0]
	if got.File != "000-mic.ogg" || got.DurationMs != 1500 || got.Origin != originMic {
		t.Errorf("part = %+v", got)
	}
	if reopened.Manifest.DurationMs != 1500 {
		t.Errorf("session duration = %d", reopened.Manifest.DurationMs)
	}
}

func TestPartsFromManifestProbesOggDuration(t *testing.T) {
	root := t.TempDir()
	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	name := "000-mic.ogg"
	data := append(oggPage(0, opusHead(0)), oggPage(48000, make([]byte, 100))...)
	if err := os.WriteFile(filepath.Join(s.Dir, "parts", name), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s.upsertPart(partMeta{Index: 0, Origin: originMic, Device: "mic.one", File: name})
	parts := partsFromManifest(s)
	if len(parts) != 1 {
		t.Fatalf("parts = %+v", parts)
	}
	if parts[0].DurationMs != 1000 {
		t.Errorf("duration = %d ms, want 1000", parts[0].DurationMs)
	}
}

func TestWriteTrackPadsGaps(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.pcm")
	b := filepath.Join(dir, "b.pcm")
	if err := os.WriteFile(a, bytes.Repeat([]byte{1}, bytesPerMs*100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, bytes.Repeat([]byte{2}, bytesPerMs*100), 0o644); err != nil {
		t.Fatal(err)
	}
	parts := []*part{
		{File: b, StartMs: 300},
		{File: a, StartMs: 0},
	}
	var out bytes.Buffer
	duration, err := writeTrack(parts, &out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if duration != 400 {
		t.Errorf("duration = %d ms, want 400", duration)
	}
	data := out.Bytes()
	if len(data) != 400*bytesPerMs {
		t.Fatalf("size = %d, want %d", len(data), 400*bytesPerMs)
	}
	// 100 ms of audio, 200 ms of silence, 100 ms of audio.
	if data[0] != 1 {
		t.Errorf("first sample = %d, want 1", data[0])
	}
	if data[150*bytesPerMs] != 0 {
		t.Errorf("gap is not silent")
	}
	if data[350*bytesPerMs] != 2 {
		t.Errorf("last part missing")
	}
}

func TestRenderTranscriptMarkupEscapes(t *testing.T) {
	tf := transcriptFile{
		StartedAt:  time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC),
		DurationMs: 10_000,
		Tracks: []trackInfo{
			{Speaker: "Me", Devices: []string{"mic <one>"}},
			{Speaker: "Them", Devices: []string{"speaker"}},
		},
		Segments: []segment{{Speaker: "Me", StartMs: 2000, Text: "a < b & c"}},
	}
	got := renderTranscriptMarkup(tf)
	if !strings.Contains(got, "a &lt; b &amp; c") {
		t.Errorf("segment text not escaped: %s", got)
	}
	if strings.Contains(got, "model") || strings.Contains(got, "parakeet") {
		t.Errorf("metadata leaked into transcript: %s", got)
	}
	if !strings.Contains(got, "<b>Me</b>") {
		t.Errorf("speaker not bold: %s", got)
	}
}

func TestRenderTranscriptMarkupGroupsConsecutiveSpeaker(t *testing.T) {
	tf := transcriptFile{
		Segments: []segment{
			{Origin: originMic, Speaker: "Me", SpeakerID: "mic:0", StartMs: 0, Text: "Hello."},
			{Origin: originMic, Speaker: "Me", SpeakerID: "mic:0", StartMs: 2000, Text: "How are you?"},
			{Origin: originSystem, Speaker: "Them", SpeakerID: "system:0", StartMs: 4000, Text: "Fine."},
			{Origin: originMic, Speaker: "Me", SpeakerID: "mic:0", StartMs: 6000, Text: "Bye."},
		},
	}
	got := renderTranscriptMarkup(tf)
	if strings.Count(got, "<b>Me</b>") != 2 {
		t.Errorf("consecutive Me segments should share one heading:\n%s", got)
	}
	if strings.Count(got, "<b>Them</b>") != 1 {
		t.Errorf("Them heading count:\n%s", got)
	}
	if !strings.Contains(got, "Hello. How are you?") {
		t.Errorf("consecutive text was not joined:\n%s", got)
	}
	if strings.Contains(got, "0:02") {
		t.Errorf("continuation timestamp should be hidden in the viewer:\n%s", got)
	}
	if !strings.Contains(got, "0:06") {
		t.Errorf("new turn timestamp missing:\n%s", got)
	}

	saved := renderMarkdown(tf)
	if !strings.Contains(saved, "**Me** 0:02") || !strings.Contains(saved, "**Them** 0:04") {
		t.Errorf("saved transcript.md rendering changed:\n%s", saved)
	}
}

func TestApplicationObjectPath(t *testing.T) {
	if got := applicationObjectPath("io.github.metruzanca.Overheard"); got != "/io/github/metruzanca/Overheard" {
		t.Errorf("path = %q", got)
	}
}

func TestFormatClock(t *testing.T) {
	cases := map[int64]string{0: "0:00", 61_000: "1:01", 3_600_000: "1:00:00", 3_661_000: "1:01:01"}
	for ms, want := range cases {
		if got := formatClock(ms); got != want {
			t.Errorf("formatClock(%d) = %q, want %q", ms, got, want)
		}
	}
}

func TestDefaultSessionsDirOverride(t *testing.T) {
	t.Setenv("OVERHEARD_SESSIONS_DIR", "/tmp/custom")
	if got := DefaultSessionsDir(); got != "/tmp/custom" {
		t.Errorf("got %q", got)
	}
}

func TestParseDefaults(t *testing.T) {
	out := `Server String: /run/user/1000/pulse/native
Library Protocol Version: 35
Server Protocol Version: 35
Default Sink: sink.one
Default Source: mic.one
Default Sample Specification: float32le 2ch 48000Hz
`
	mic, sink := parseDefaults(out)
	if mic != "mic.one" || sink != "sink.one" {
		t.Errorf("got mic=%q sink=%q", mic, sink)
	}
}

func TestDefaultSessionsDirUsesMusicDir(t *testing.T) {
	t.Setenv("OVERHEARD_SESSIONS_DIR", "")
	t.Setenv("XDG_MUSIC_DIR", "/tmp/music")
	if got, want := DefaultSessionsDir(), "/tmp/music/overheard/sessions"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	if got := loadSettings(); got.OpenOnStartup {
		t.Fatal("fresh settings should start disabled")
	}

	want := settings{OpenOnStartup: true, MicSource: "mic-usb", SystemSink: "speakers"}
	if err := want.save(); err != nil {
		t.Fatal(err)
	}
	if got := loadSettings(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestAutostartFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("FLATPAK_ID", "")

	enabled, err := setAutostartFile(true)
	if err != nil || !enabled {
		t.Fatalf("enable = %v, %v", enabled, err)
	}
	path := filepath.Join(dir, "autostart", appID+".desktop")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "Exec=") || !strings.Contains(string(data), "overheardd") {
		t.Errorf("autostart entry does not launch the daemon: %s", data)
	}
	// KDE ignores the GNOME key, so the entry must also be valid as plain XDG
	// autostart and wait for the panel before registering a tray item.
	for _, want := range []string{"X-GNOME-Autostart-enabled=true", "X-KDE-autostart-after=panel", "Hidden=false"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("autostart entry is missing %q: %s", want, data)
		}
	}

	enabled, err = setAutostartFile(false)
	if err != nil || enabled {
		t.Fatalf("disable = %v, %v", enabled, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("autostart entry still exists: %v", err)
	}
}

func TestResolveSessionDir(t *testing.T) {
	root := t.TempDir()
	id := "20261209-104256"
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, arg := range []string{id, dir} {
		got, err := resolveSessionDir(root, arg)
		if err != nil {
			t.Fatalf("resolve %q: %v", arg, err)
		}
		if got != dir {
			t.Errorf("resolve %q = %q, want %q", arg, got, dir)
		}
	}
	if _, err := resolveSessionDir(root, "missing"); err == nil {
		t.Error("missing session resolved without an error")
	}
}

func TestListJSON(t *testing.T) {
	root := t.TempDir()
	id := "20261209-104256"
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(filepath.Join(dir, "parts"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := sessionManifest{
		Schema:     transcriptSchema,
		ID:         id,
		StartedAt:  time.Date(2026, 12, 9, 10, 42, 56, 0, time.UTC),
		Status:     statusDone,
		DurationMs: 63_000,
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	opts := &cliOptions{sessionsDir: root, modelsDir: t.TempDir()}
	cmd := newRootCommand(opts)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"list", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}

	var got []sessionSummary
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if len(got) != 1 || got[0].ID != id || got[0].DurationMs != 63_000 {
		t.Errorf("unexpected list output: %+v", got)
	}
}

func TestPunctuationStaysWithPreviousSentence(t *testing.T) {
	tokens := []string{" yes", ".", " It", " is", "."}
	times := []float64{0.0, 1.2, 1.3, 1.5, 1.6}
	segs := segmentsFromTokens(tokens, times, nil)
	if len(segs) != 2 {
		t.Fatalf("got %d segments: %+v", len(segs), segs)
	}
	if segs[0].Text != "yes." {
		t.Errorf("first segment = %q", segs[0].Text)
	}
	if segs[1].Text != "It is." {
		t.Errorf("second segment = %q", segs[1].Text)
	}
}

func TestPrettyDeviceName(t *testing.T) {
	cases := map[string]string{
		"alsa_input.usb-Generic_Razer_Seiren_V3_Chroma_000000000000000-00.analog-stereo": "Generic Razer Seiren V3 Chroma",
		"alsa_output.usb-SteelSeries_Arctis_Nova_Pro_Wireless-00.analog-stereo.monitor":  "SteelSeries Arctis Nova Pro Wireless",
		"alsa_output.pci-0000_09_00.4.iec958-stereo":                                     "pci-0000 09 00.4",
	}
	for in, want := range cases {
		if got := prettyDeviceName(in); got != want {
			t.Errorf("prettyDeviceName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderMarkdownHasNoMetadata(t *testing.T) {
	tf := transcriptFile{
		StartedAt:  time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC),
		DurationMs: 18_000,
		Tracks: []trackInfo{
			{Speaker: "Me", Devices: []string{"mic-device"}},
			{Speaker: "Them", Devices: []string{"sink.monitor"}},
		},
		Segments: []segment{{Speaker: "Them", StartMs: 3000, Text: "hello"}},
	}
	got := renderMarkdown(tf)
	want := "**Them** 0:03\n\nhello\n\n"
	if got != want {
		t.Errorf("renderMarkdown = %q, want %q", got, want)
	}
}

func TestDeleteSession(t *testing.T) {
	root := t.TempDir()
	a := New(root, t.TempDir())

	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "transcript.md"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.deleteSession(s.Dir); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(s.Dir); !os.IsNotExist(err) {
		t.Errorf("session directory still exists")
	}

	if err := a.deleteSession(t.TempDir()); err == nil {
		t.Errorf("expected a refusal for a directory outside the sessions root")
	}
	if err := a.deleteSession(root); err == nil {
		t.Errorf("expected a refusal for the sessions root")
	}

	busy, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.busy = true
	a.mu.Unlock()
	if err := a.deleteSession(busy.Dir); err == nil {
		t.Errorf("expected a refusal while busy")
	}
	a.mu.Lock()
	a.busy = false
	a.mu.Unlock()

	active, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.rec = &recorder{}
	a.sess = active
	a.mu.Unlock()
	if err := a.deleteSession(active.Dir); err == nil {
		t.Errorf("expected a refusal while recording")
	}
	a.mu.Lock()
	a.rec, a.sess = nil, nil
	a.mu.Unlock()

	if err := a.deleteSession(active.Dir); err != nil {
		t.Errorf("delete after stopping: %v", err)
	}
}

func TestNormalizeSessionName(t *testing.T) {
	got, err := normalizeSessionName("  Sprint \t planning\n")
	if err != nil {
		t.Fatal(err)
	}
	if got != "Sprint planning" {
		t.Errorf("name = %q", got)
	}
	if got, err := normalizeSessionName("   "); err != nil || got != "" {
		t.Errorf("blank name = %q, %v", got, err)
	}
	if _, err := normalizeSessionName(strings.Repeat("x", maxSessionNameRunes+1)); err == nil {
		t.Error("expected long name error")
	}
}

func TestRenameSessionPersistsInManifestAndList(t *testing.T) {
	root := t.TempDir()
	a := New(root, t.TempDir())
	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.renameSession(s.Dir, "  Weekly   sync "); err != nil {
		t.Fatal(err)
	}
	reopened, err := openSession(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Manifest.Name != "Weekly sync" {
		t.Errorf("manifest name = %q", reopened.Manifest.Name)
	}
	sums, err := loadSessions(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 || sums[0].Name != "Weekly sync" {
		t.Errorf("summaries = %+v", sums)
	}
	if sameSummaries(sums, []sessionSummary{{Dir: sums[0].Dir, ID: sums[0].ID, Name: "Other", StartedAt: sums[0].StartedAt}}) {
		t.Error("a renamed session should change the summary")
	}
	if err := a.renameSession(t.TempDir(), "Nope"); err == nil {
		t.Error("rename outside sessions root should fail")
	}
	if err := a.renameSession(s.Dir, strings.Repeat("x", maxSessionNameRunes+1)); err == nil {
		t.Error("long name should fail")
	}
}

func TestLoadSessionsMarksInterruptedRecording(t *testing.T) {
	root := t.TempDir()
	stale, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	live, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := lockRecording(live.Dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlockRecording(lock, live.Dir)

	sums, err := loadSessions(root)
	if err != nil {
		t.Fatal(err)
	}
	status := make(map[string]string, len(sums))
	for _, s := range sums {
		status[s.Dir] = s.Status
	}
	if got := status[stale.Dir]; got != statusInterrupted {
		t.Errorf("abandoned session status = %q, want %q", got, statusInterrupted)
	}
	if got := status[live.Dir]; got != statusRecording {
		t.Errorf("live session status = %q, want %q", got, statusRecording)
	}
}

func TestSameSummaries(t *testing.T) {
	base := []sessionSummary{{
		Dir:       "/sessions/a",
		ID:        "a",
		StartedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
		Status:    statusDone,
		Model:     "whisper-small",
		Snippet:   "hello",
		HasAudio:  true,
		HasText:   true,
	}}
	if !sameSummaries(base, append([]sessionSummary(nil), base...)) {
		t.Error("identical summaries should match")
	}
	changed := append([]sessionSummary(nil), base...)
	changed[0].Status = statusFailed
	if sameSummaries(base, changed) {
		t.Error("a status change should differ")
	}
	changed = append([]sessionSummary(nil), base...)
	changed[0].Snippet = "hello again"
	if sameSummaries(base, changed) {
		t.Error("a snippet change should differ")
	}
	if sameSummaries(base, nil) {
		t.Error("a removed session should differ")
	}
}
