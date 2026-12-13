package overheard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuiltinSummaryTemplatesAreUsable(t *testing.T) {
	seen := make(map[string]bool, len(builtinSummaryTemplates))
	for _, tpl := range builtinSummaryTemplates {
		if tpl.ID == "" || tpl.Name == "" || tpl.Prompt == "" {
			t.Errorf("template is missing a field: %+v", tpl)
		}
		if seen[tpl.ID] {
			t.Errorf("duplicate template id %q", tpl.ID)
		}
		seen[tpl.ID] = true
		if !tpl.Builtin {
			t.Errorf("%s should be marked built in", tpl.ID)
		}
	}
	for _, id := range []string{"general", "standup", "interview"} {
		if !seen[id] {
			t.Errorf("missing built-in template %q", id)
		}
	}
}

func TestResolveSummaryTemplate(t *testing.T) {
	a := &App{cfg: settings{}}
	tpl, err := a.resolveSummaryTemplate("")
	if err != nil || tpl.ID != "general" {
		t.Fatalf("empty id: %+v, %v", tpl, err)
	}
	if _, err := a.resolveSummaryTemplate("nope"); err == nil {
		t.Fatal("unknown template should fail")
	}

	a.cfg.SummaryTemplates = []summaryTemplate{{
		ID: "custom", Name: "Custom", Prompt: "Do the thing.", Builtin: true,
	}}
	tpl, err = a.resolveSummaryTemplate("custom")
	if err != nil {
		t.Fatal(err)
	}
	if tpl.Builtin {
		t.Error("user templates must not claim to be built in")
	}
}

func TestRenderSummaryInput(t *testing.T) {
	tf := transcriptFile{Segments: []segment{
		{Origin: originMic, Speaker: "Me", StartMs: 1000, Text: "Hello there"},
		{Origin: originSystem, Speaker: "Them", StartMs: 65000, Text: "  General Kenobi  "},
		{Origin: originSystem, StartMs: 70000, Text: ""},
	}}
	got, warnings := renderSummaryInput(tf)
	want := "[0:01] Me: Hello there\n[1:05] Them: General Kenobi\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if len(warnings) != 0 {
		t.Errorf("unexpected warnings: %v", warnings)
	}
}

func TestRenderSummaryInputTruncates(t *testing.T) {
	var segs []segment
	text := strings.Repeat("a", 200)
	for i := 0; i < 1000; i++ {
		segs = append(segs, segment{Origin: originMic, Speaker: "Me", StartMs: int64(i) * 1000, Text: text})
	}
	got, warnings := renderSummaryInput(transcriptFile{Segments: segs})
	if n := utf8.RuneCountInString(got); n > maxSummaryInputRunes {
		t.Errorf("input is %d runes, over the %d cap", n, maxSummaryInputRunes)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "truncated") {
		t.Errorf("expected one truncation warning, got %v", warnings)
	}
}

func newTestSummaryServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestSummaryClientSendsPromptAndTranscript(t *testing.T) {
	tpl := builtinSummaryTemplates[0]
	var got chatRequest
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer test-key" {
			t.Errorf("Authorization = %q", auth)
		}
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &got); err != nil {
			t.Errorf("request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"# Summary\nDone"}}]}`)
	})

	client := newSummaryClient(summaryConfig{BaseURL: srv.URL + "/v1", Model: "test-model", APIKey: "test-key"})
	text, err := client.complete(context.Background(), tpl, "[0:01] Me: hello")
	if err != nil {
		t.Fatal(err)
	}
	if text != "# Summary\nDone" {
		t.Errorf("text = %q", text)
	}
	if got.Model != "test-model" {
		t.Errorf("model = %q", got.Model)
	}
	if len(got.Messages) != 2 || got.Messages[0].Role != "system" || got.Messages[0].Content != tpl.Prompt {
		t.Errorf("system message = %+v", got.Messages)
	}
	if got.Messages[1].Role != "user" || got.Messages[1].Content != "[0:01] Me: hello" {
		t.Errorf("user message = %+v", got.Messages[1])
	}
}

func TestSummaryClientOmitsAuthWithoutKey(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			t.Error("request should not carry an Authorization header")
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	client := newSummaryClient(summaryConfig{BaseURL: srv.URL, Model: "local"})
	if _, err := client.complete(context.Background(), builtinSummaryTemplates[0], "x"); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryClientAcceptsFullEndpoint(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	})
	client := newSummaryClient(summaryConfig{BaseURL: srv.URL + "/chat/completions", Model: "m"})
	if _, err := client.complete(context.Background(), builtinSummaryTemplates[0], "x"); err != nil {
		t.Fatal(err)
	}
}

func TestSummaryClientProviderError(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
	})
	client := newSummaryClient(summaryConfig{BaseURL: srv.URL, Model: "m", APIKey: "bad"})
	_, err := client.complete(context.Background(), builtinSummaryTemplates[0], "x")
	if err == nil || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("err = %v", err)
	}
}

func TestSummaryClientRejectsEmptyChoices(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[]}`)
	})
	client := newSummaryClient(summaryConfig{BaseURL: srv.URL, Model: "m"})
	_, err := client.complete(context.Background(), builtinSummaryTemplates[0], "x")
	if err == nil || !strings.Contains(err.Error(), "no choices") {
		t.Fatalf("err = %v", err)
	}
}

func writeTestTranscript(t *testing.T, dir string) {
	t.Helper()
	tf := transcriptFile{
		Schema:     transcriptSchema,
		SessionID:  "test",
		DurationMs: 120000,
		Model:      "test-asr",
		Segments: []segment{
			{Origin: originMic, Speaker: "Me", StartMs: 0, Text: "We should ship on Friday."},
			{Origin: originSystem, Speaker: "Them", StartMs: 3000, Text: "I will write the release notes."},
		},
	}
	if err := writeTranscript(dir, tf); err != nil {
		t.Fatal(err)
	}
}

func TestRequestSummaryWritesFiles(t *testing.T) {
	dir := t.TempDir()
	writeTestTranscript(t, dir)
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"# Summary\nShip Friday."}}]}`)
	})

	client := newSummaryClient(summaryConfig{BaseURL: srv.URL, Model: "test-model", APIKey: "k"})
	tpl := builtinSummaryTemplates[0]
	sf, err := requestSummary(context.Background(), dir, client, tpl, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSummary(dir, sf); err != nil {
		t.Fatal(err)
	}
	if sf.TranscriptHash == "" || sf.Template != tpl.ID {
		t.Errorf("summary record = %+v", sf)
	}
	got, err := readSummary(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "# Summary\nShip Friday." {
		t.Errorf("text = %q", got.Text)
	}
	md, err := os.ReadFile(filepath.Join(dir, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(md), "Ship Friday.") {
		t.Errorf("summary.md = %q", md)
	}
	if summaryStale(dir, got) {
		t.Error("a fresh summary should not be stale")
	}
}

func TestRequestSummaryStoresError(t *testing.T) {
	dir := t.TempDir()
	writeTestTranscript(t, dir)
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":{"message":"slow down"}}`)
	})
	client := newSummaryClient(summaryConfig{BaseURL: srv.URL, Model: "m"})
	sf, err := requestSummary(context.Background(), dir, client, builtinSummaryTemplates[0], nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if sf.Error == "" {
		t.Error("the record must carry the error")
	}
	if err := writeSummary(dir, sf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.md")); !os.IsNotExist(err) {
		t.Error("a failed summary must not write summary.md")
	}
}

func TestRequestSummaryNeedsTranscript(t *testing.T) {
	dir := t.TempDir()
	client := newSummaryClient(summaryConfig{BaseURL: "http://127.0.0.1:1", Model: "m"})
	_, err := requestSummary(context.Background(), dir, client, builtinSummaryTemplates[0], nil)
	if err == nil || !strings.Contains(err.Error(), "no transcript") {
		t.Fatalf("err = %v", err)
	}
}

func TestSummaryBecomesStaleAfterTranscriptChange(t *testing.T) {
	dir := t.TempDir()
	writeTestTranscript(t, dir)
	sf := summaryFile{Schema: summarySchema, Text: "old", TranscriptHash: "nope"}
	if !summaryStale(dir, sf) {
		t.Fatal("a different hash must be stale")
	}
	sf.TranscriptHash = ""
	if summaryStale(dir, sf) {
		t.Fatal("a summary without a hash is not tracked")
	}
}

func TestLoadSessionsReadsSummary(t *testing.T) {
	root := t.TempDir()
	s, err := createSession(root)
	if err != nil {
		t.Fatal(err)
	}
	s.setStatus(statusDone, "")
	s.setSummaryTemplate("standup")
	writeTestTranscript(t, s.Dir)

	if err := writeSummary(s.Dir, summaryFile{
		Schema: summarySchema, Template: "standup", TemplateName: "Standup",
		Text: "# Standup summary",
	}); err != nil {
		t.Fatal(err)
	}

	sums, err := loadSessions(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 1 {
		t.Fatalf("got %d sessions", len(sums))
	}
	if !sums[0].HasSummary || sums[0].SummaryTemplate != "standup" {
		t.Errorf("summary fields = %+v", sums[0])
	}
}

func TestSetSummaryConfigStoresKey(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("OVERHEARD_SUMMARY_API_KEY", "")
	t.Setenv("OVERHEARD_SUMMARY_BASE_URL", "")
	t.Setenv("OVERHEARD_SUMMARY_MODEL", "")

	a := New(t.TempDir(), t.TempDir())
	if err := a.setSummaryConfig("http://127.0.0.1:8080/v1", "local-model", "secret"); err != nil {
		t.Fatal(err)
	}
	view := a.summaryConfigView()
	if !view.Ready || view.APIKey != "secret" {
		t.Errorf("view = %+v", view)
	}
	if !a.hasSummaryKey() {
		t.Error("the daemon should know a key is set")
	}
	path, err := secretsPath()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("secrets mode = %o, want 600", got)
	}
	settingsFile, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(settingsFile); err == nil && strings.Contains(string(data), "secret") {
		t.Error("the API key must not be written to settings.json")
	}
	// Clearing the fields removes the key, which is how Settings turns the
	// feature off.
	if err := a.setSummaryConfig("", "", ""); err != nil {
		t.Fatal(err)
	}
	if view := a.summaryConfigView(); view.APIKey != "" || view.Ready {
		t.Errorf("view after clearing = %+v", view)
	}
	if a.hasSummaryKey() {
		t.Error("the daemon should know the key was cleared")
	}
}

func TestSetSummaryConfigRejectsHalfEndpoint(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := New(t.TempDir(), t.TempDir())
	if err := a.setSummaryConfig("https://example.com/v1", "", ""); err == nil {
		t.Fatal("a URL without a model should fail")
	}
	if err := a.setSummaryConfig("ftp://example.com", "m", ""); err == nil {
		t.Fatal("a non-http URL should fail")
	}
}

func TestSetSummaryTemplateUpdatesLiveSession(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := New(t.TempDir(), t.TempDir())
	s, err := createSession(a.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	a.sess = s
	if err := a.setSummaryTemplate("standup"); err != nil {
		t.Fatal(err)
	}
	if got := s.summaryTemplate(); got != "standup" {
		t.Errorf("session template = %q", got)
	}
	if err := a.setSummaryTemplate(""); err != nil {
		t.Fatal(err)
	}
	if got := s.summaryTemplate(); got != "" {
		t.Errorf("session template = %q", got)
	}
	if err := a.setSummaryTemplate("missing"); err == nil {
		t.Fatal("unknown template should fail")
	}
}

func summaryTestApp(t *testing.T, srvURL, key string) (*App, *session) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("OVERHEARD_SUMMARY_API_KEY", "")
	t.Setenv("OVERHEARD_SUMMARY_BASE_URL", "")
	t.Setenv("OVERHEARD_SUMMARY_MODEL", "")
	a := New(t.TempDir(), t.TempDir())
	s, err := createSession(a.sessionsDir)
	if err != nil {
		t.Fatal(err)
	}
	s.setStatus(statusDone, "")
	writeTestTranscript(t, s.Dir)
	if srvURL != "" {
		if err := a.setSummaryConfig(srvURL, "test-model", key); err != nil {
			t.Fatal(err)
		}
	}
	return a, s
}

func TestAutoSummarizeWritesSummary(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"# Summary\nShip it."}}]}`)
	})
	a, s := summaryTestApp(t, srv.URL, "key")
	s.setSummaryTemplate("general")

	a.autoSummarize(context.Background(), s, nil)
	sf, err := readSummary(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if sf.Error != "" || !strings.Contains(sf.Text, "Ship it.") {
		t.Errorf("summary = %+v", sf)
	}
}

func TestAutoSummarizeWithoutEndpointRecordsError(t *testing.T) {
	a, s := summaryTestApp(t, "", "")
	// A key without an endpoint is a misconfiguration, not a missing key.
	if err := a.setSummaryConfig("", "", "key"); err != nil {
		t.Fatal(err)
	}
	s.setSummaryTemplate("standup")

	a.autoSummarize(context.Background(), s, nil)
	sf, err := readSummary(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sf.Error, "no summary endpoint") {
		t.Errorf("error = %q", sf.Error)
	}
}

func TestAutoSummarizeSkipsWithoutKey(t *testing.T) {
	called := false
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		called = true
		io.WriteString(w, `{"choices":[{"message":{"content":"nope"}}]}`)
	})
	a, s := summaryTestApp(t, srv.URL, "")
	s.setSummaryTemplate("general")

	a.autoSummarize(context.Background(), s, nil)
	if called {
		t.Error("automatic summaries must not call the endpoint without a key")
	}
	if _, err := os.Stat(filepath.Join(s.Dir, "summary.json")); !os.IsNotExist(err) {
		t.Error("automatic summaries must not write a summary without a key")
	}
}

func TestAutoSummarizeSkipsWithoutTemplate(t *testing.T) {
	a, s := summaryTestApp(t, "http://127.0.0.1:1", "")
	a.autoSummarize(context.Background(), s, nil)
	if _, err := os.Stat(filepath.Join(s.Dir, "summary.json")); !os.IsNotExist(err) {
		t.Error("no template must not write a summary")
	}
}

func TestRunSummarySynchronously(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"# Standup summary\nAll good."}}]}`)
	})
	a, s := summaryTestApp(t, srv.URL, "")
	if err := a.RunSummary(s.Dir, "standup"); err != nil {
		t.Fatal(err)
	}
	sf, err := readSummary(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if sf.Template != "standup" || !strings.Contains(sf.Text, "All good.") {
		t.Errorf("summary = %+v", sf)
	}
}

// TestRunSummaryOutsideSessionsRoot pins the CLI behavior: an explicit path is
// allowed even when it is not under the configured sessions directory.
func TestRunSummaryOutsideSessionsRoot(t *testing.T) {
	srv := newTestSummaryServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[{"message":{"content":"# Summary\nDone."}}]}`)
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("OVERHEARD_SUMMARY_API_KEY", "")
	t.Setenv("OVERHEARD_SUMMARY_BASE_URL", "")
	t.Setenv("OVERHEARD_SUMMARY_MODEL", "")

	a := New(t.TempDir(), t.TempDir())
	dir := t.TempDir()
	writeTestTranscript(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(`{"schema":2,"id":"outside","status":"done"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.setSummaryConfig(srv.URL, "test-model", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.RunSummary(dir, "general"); err != nil {
		t.Fatal(err)
	}
	sf, err := readSummary(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sf.Text, "Done.") {
		t.Errorf("summary = %+v", sf)
	}
}
