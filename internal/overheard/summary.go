package overheard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	summarySchema = 1

	// maxSummaryInputRunes caps what is sent to the endpoint. A long meeting
	// can outgrow a model's context, so the transcript is cut at a segment
	// boundary and the summary records that it was.
	maxSummaryInputRunes = 150000

	summaryRequestTimeout = 3 * time.Minute
)

// summaryTemplate is the prompt for one kind of summary. The template is the
// system message; the transcript is the user message.
type summaryTemplate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	Builtin     bool   `json:"builtin,omitempty"`
}

// SummaryTemplateIDNone means "do not summarize this recording".
const summaryTemplateNone = ""

var builtinSummaryTemplates = []summaryTemplate{
	{
		ID:          "general",
		Name:        "General meeting",
		Builtin:     true,
		Description: "Overview, key points, decisions and action items at the end.",
		Prompt: `You write meeting summaries from a transcript.

Use only the transcript in the user message. Do not invent facts, names, decisions or action items. Write in the language of the transcript. Use the speaker labels exactly as they appear.

Produce Markdown with these sections, in this order:

# Summary
A short overview of the meeting in a few sentences.

# Key points
The main topics and what was said about each one.

# Decisions
What was decided. Write "None recorded." when nothing was decided.

# Action items
A checklist at the very end of the answer, one line per task, naming the owner and any due date that the transcript states. Use the form "- [ ] Owner: task (due: date)". Write "- [ ] None recorded." when there are none.

Do not add a preamble or closing remark.`,
	},
	{
		ID:          "standup",
		Name:        "Standup",
		Builtin:     true,
		Description: "Each person's done, next and blockers.",
		Prompt: `You write standup summaries from a transcript.

Use only the transcript in the user message. Attribute a statement to the speaker label that made it. Do not invent progress, plans or blockers. Write in the language of the transcript.

Produce Markdown in this shape:

# Standup summary
One or two sentences on the theme of the standup.

# Status by person

For each person who spoke, a section named with their speaker label:

## <speaker label>
- Done: what they finished since the last standup
- Next: what they plan to do next
- Blockers: what is in their way

Write "Not mentioned." for a field the person did not cover. Do not create a section for someone who did not speak.

# Action items
A checklist at the very end, one line per task with an owner where the transcript names one. Use the form "- [ ] Owner: task". Write "- [ ] None recorded." when there are none.`,
	},
	{
		ID:          "interview",
		Name:        "Job interview",
		Builtin:     true,
		Description: "Candidate overview, evidence, concerns and next steps.",
		Prompt: `You summarize a job interview from a transcript.

Use only the transcript in the user message. Every claim must be supported by something the candidate or interviewer said, and you may name the evidence briefly. Do not invent experience or skills. Write in the language of the transcript.

Do not comment on or infer protected characteristics such as age, gender, race, ethnicity, religion, disability, nationality, marital status or sexual orientation. Keep to the job-relevant content.

Produce Markdown with these sections:

# Candidate overview
A short neutral profile based on what was discussed.

# Experience and skills
Bullet points with the evidence from the transcript.

# Strengths
What the interview supports, with evidence.

# Concerns and follow-ups
Gaps, unclear answers and topics that need a follow-up. Write "None recorded." when there are none.

# Suggested next steps
A decision-oriented list for the hiring team. Do not state a hiring decision the transcript does not contain.`,
	},
}

// summaryConfig is everything one request needs. It never crosses D-Bus as a
// whole: the API key stays in the daemon.
type summaryConfig struct {
	BaseURL  string
	Model    string
	APIKey   string
	Template string
}

func (c summaryConfig) ready() bool {
	return strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.Model) != ""
}

// summaryConfigView is the daemon's answer for the window. The key is included
// because Settings shows it; both processes run as the same user and talk over
// the session bus.
type summaryConfigView struct {
	BaseURL   string            `json:"baseURL"`
	Model     string            `json:"model"`
	APIKey    string            `json:"apiKey"`
	Template  string            `json:"template"`
	Templates []summaryTemplate `json:"templates"`
	Ready     bool              `json:"ready"`
}

// summaryFile is stored next to the transcript as summary.json. A failure is
// recorded here instead of failing the session.
type summaryFile struct {
	Schema         int       `json:"schema"`
	Template       string    `json:"template"`
	TemplateName   string    `json:"template_name"`
	Model          string    `json:"model"`
	BaseURL        string    `json:"base_url"`
	CreatedAt      time.Time `json:"created_at"`
	TranscriptHash string    `json:"transcript_sha256,omitempty"`
	Warnings       []string  `json:"warnings,omitempty"`
	Error          string    `json:"error,omitempty"`
	Text           string    `json:"text"`
}

// summaryTemplates merges the built-ins with the user's own templates.
func summaryTemplates(cfg settings) []summaryTemplate {
	out := make([]summaryTemplate, 0, len(builtinSummaryTemplates)+len(cfg.SummaryTemplates))
	seen := make(map[string]bool, len(builtinSummaryTemplates))
	out = append(out, builtinSummaryTemplates...)
	for _, t := range builtinSummaryTemplates {
		seen[t.ID] = true
	}
	for _, t := range cfg.SummaryTemplates {
		if t.ID == "" || t.Name == "" || t.Prompt == "" || seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		t.Builtin = false
		out = append(out, t)
	}
	return out
}

// allSummaryTemplates merges the built-ins with the user's own templates.
func (a *App) allSummaryTemplates() []summaryTemplate {
	return summaryTemplates(a.settingsSnapshot())
}

// resolveSummaryTemplate finds a template by id. An empty id resolves to the
// default general meeting template.
func (a *App) resolveSummaryTemplate(id string) (summaryTemplate, error) {
	if id == "" {
		id = "general"
	}
	for _, t := range a.allSummaryTemplates() {
		if t.ID == id {
			return t, nil
		}
	}
	return summaryTemplate{}, fmt.Errorf("unknown summary template %q", id)
}

// applySummaryTemplateFlag applies a CLI override without persisting it. An
// empty id disables the saved template for this run.
func (a *App) applySummaryTemplateFlag(id string) error {
	if id != "" {
		tpl, err := a.resolveSummaryTemplate(id)
		if err != nil {
			return err
		}
		id = tpl.ID
	}
	a.mu.Lock()
	a.cfg.SummaryTemplate = id
	a.mu.Unlock()
	return nil
}

// applySummaryEndpointFlags applies CLI overrides without persisting them.
func (a *App) applySummaryEndpointFlags(baseURL, model string) error {
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	if (baseURL == "") != (model == "") {
		return errors.New("set both --summary-base-url and --summary-model, or neither")
	}
	if baseURL != "" {
		if err := validateSummaryURL(baseURL); err != nil {
			return err
		}
		a.mu.Lock()
		a.cfg.SummaryBaseURL = baseURL
		a.cfg.SummaryModel = model
		a.mu.Unlock()
	}
	return nil
}

// RunSummary generates a summary synchronously for the command line. The
// caller has already resolved the path; unlike the D-Bus entry point it may
// live outside the configured sessions root.
func (a *App) RunSummary(dir, templateID string) error {
	dir = filepath.Clean(dir)
	if templateID == "" {
		templateID = a.settingsSnapshot().SummaryTemplate
	}
	tpl, err := a.resolveSummaryTemplate(templateID)
	if err != nil {
		return err
	}
	cfg := a.summaryConfigSnapshot()
	if !cfg.ready() {
		return errors.New("set a summary endpoint and model first")
	}
	s, err := openSession(dir)
	if err != nil {
		return err
	}
	return a.summarizeSession(a.ctx, s, tpl, cfg, progressPrinter(new(string)))
}

// summaryConfigSnapshot reads the saved endpoint and key. Environment
// variables win, which keeps keys out of the settings file for CLI use.
func (a *App) summaryConfigSnapshot() summaryConfig {
	cfg := a.settingsSnapshot()
	sec := loadSecrets()
	c := summaryConfig{
		BaseURL:  strings.TrimSpace(cfg.SummaryBaseURL),
		Model:    strings.TrimSpace(cfg.SummaryModel),
		APIKey:   strings.TrimSpace(sec.SummaryAPIKey),
		Template: cfg.SummaryTemplate,
	}
	if v := strings.TrimSpace(os.Getenv("OVERHEARD_SUMMARY_BASE_URL")); v != "" {
		c.BaseURL = v
	}
	if v := strings.TrimSpace(os.Getenv("OVERHEARD_SUMMARY_MODEL")); v != "" {
		c.Model = v
	}
	if v := strings.TrimSpace(os.Getenv("OVERHEARD_SUMMARY_API_KEY")); v != "" {
		c.APIKey = v
	}
	return c
}

func (a *App) summaryConfigView() summaryConfigView {
	cfg := a.summaryConfigSnapshot()
	return summaryConfigView{
		BaseURL:   cfg.BaseURL,
		Model:     cfg.Model,
		APIKey:    cfg.APIKey,
		Template:  cfg.Template,
		Templates: a.allSummaryTemplates(),
		Ready:     cfg.ready(),
	}
}

// availableSummaryKey reports whether a key is configured for summaries,
// either on disk or through the environment.
func availableSummaryKey() bool {
	if strings.TrimSpace(os.Getenv("OVERHEARD_SUMMARY_API_KEY")) != "" {
		return true
	}
	return strings.TrimSpace(loadSecrets().SummaryAPIKey) != ""
}

func (a *App) hasSummaryKey() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.summaryKeySet
}

// setSummaryConfig validates and stores the endpoint. An empty apiKey clears
// the stored key, which is how Settings removes one.
func (a *App) setSummaryConfig(baseURL, model, apiKey string) error {
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	apiKey = strings.TrimSpace(apiKey)
	if (baseURL == "") != (model == "") {
		return errors.New("set both the endpoint URL and the model, or leave both empty")
	}
	if baseURL != "" {
		if err := validateSummaryURL(baseURL); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.cfg.SummaryBaseURL = baseURL
	a.cfg.SummaryModel = model
	cfg := a.cfg
	a.mu.Unlock()
	if err := cfg.save(); err != nil {
		return err
	}
	sec := loadSecrets()
	if sec.SummaryAPIKey != apiKey {
		sec.SummaryAPIKey = apiKey
		if err := sec.save(); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.summaryKeySet = apiKey != "" || strings.TrimSpace(os.Getenv("OVERHEARD_SUMMARY_API_KEY")) != ""
	a.mu.Unlock()
	return nil
}

func validateSummaryURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("endpoint must be an http or https URL")
	}
	return nil
}

// setSummaryTemplate stores the template for the next recording and applies it
// to the current one, so the choice can change mid-recording.
func (a *App) setSummaryTemplate(id string) error {
	id = strings.TrimSpace(id)
	if id != summaryTemplateNone {
		tpl, err := a.resolveSummaryTemplate(id)
		if err != nil {
			return err
		}
		// Store the canonical id rather than the user's spelling.
		id = tpl.ID
	}
	a.mu.Lock()
	a.cfg.SummaryTemplate = id
	s := a.sess
	cfg := a.cfg
	a.mu.Unlock()
	if err := cfg.save(); err != nil {
		return err
	}
	if s != nil {
		s.setSummaryTemplate(id)
	}
	return nil
}

// autoSummarize runs the template chosen for the session, if any. It is used
// after Stop and on a successful retry. Failures are stored in summary.json
// and never flip the session to failed.
func (a *App) autoSummarize(ctx context.Context, s *session, progress progressFunc) {
	id := s.summaryTemplate()
	if id == "" {
		return
	}
	// The record page only offers a template when a key is set, so a session
	// recorded without one should not try to summarize on its own. Manual
	// summaries still work for a keyless local server.
	if !a.hasSummaryKey() {
		return
	}
	tpl, err := a.resolveSummaryTemplate(id)
	if err != nil {
		a.recordSummaryFailure(s.Dir, id, "", err)
		return
	}
	cfg := a.summaryConfigSnapshot()
	if !cfg.ready() {
		a.recordSummaryFailure(s.Dir, tpl.ID, tpl.Name, errors.New("no summary endpoint is configured"))
		return
	}
	if err := a.summarizeSession(ctx, s, tpl, cfg, progress); err != nil {
		// summarizeSession persisted the failure with the request record.
		return
	}
}

// recordSummaryFailure stores an error for a summary that never reached the
// endpoint, so the session detail can explain what happened.
func (a *App) recordSummaryFailure(dir, id, name string, err error) {
	sf := summaryFile{
		Schema:       summarySchema,
		Template:     id,
		TemplateName: name,
		CreatedAt:    time.Now(),
		Error:        err.Error(),
	}
	if writeErr := writeSummary(dir, sf); writeErr != nil {
		logf("record summary failure: %v", writeErr)
		return
	}
	logf("summary for template %s skipped: %v", id, err)
}

// summarize is the manual trigger from the window and the CLI. It runs on a
// goroutine and reports through the same progress channel as transcription.
func (a *App) summarize(dir, templateID string) error {
	dir, err := a.sessionDir(dir)
	if err != nil {
		return err
	}
	tpl, err := a.resolveSummaryTemplate(templateID)
	if err != nil {
		return err
	}
	cfg := a.summaryConfigSnapshot()
	if !cfg.ready() {
		return errors.New("configure a summary endpoint in Settings first")
	}

	a.mu.Lock()
	if a.rec != nil {
		a.mu.Unlock()
		return errors.New("stop the recording first")
	}
	if a.busy {
		a.mu.Unlock()
		return errors.New("wait for the current session to finish")
	}
	a.busy = true
	a.lastErr = ""
	a.progress = 0
	a.message = "Writing summary"
	a.mu.Unlock()

	go func() {
		defer func() {
			a.mu.Lock()
			a.busy = false
			a.progress = 0
			a.message = ""
			a.mu.Unlock()
		}()
		s, err := openSession(dir)
		if err != nil {
			a.setError(err)
			return
		}
		if err := a.summarizeSession(a.ctx, s, tpl, cfg, a.reportProgress); err != nil {
			a.setError(err)
		}
	}()
	return nil
}

// summarizeSession reads the current transcript, asks the endpoint for a
// summary and writes the result. Errors are stored in summary.json so the
// session stays usable and the failure is visible where it happened.
func (a *App) summarizeSession(ctx context.Context, s *session, tpl summaryTemplate, cfg summaryConfig, progress progressFunc) error {
	report(progress, 1, "Writing summary")
	sum, err := requestSummary(ctx, s.Dir, newSummaryClient(cfg), tpl, progress)
	if writeErr := writeSummary(s.Dir, sum); writeErr != nil && err == nil {
		err = writeErr
	}
	if err != nil {
		logf("summary for %s failed: %v", s.Manifest.ID, err)
		return err
	}
	logf("summary for %s written with template %s", s.Manifest.ID, tpl.ID)
	return nil
}

// requestSummary performs one summary request and returns the record that
// should be stored. On failure the record carries the error so the caller can
// persist it.
func requestSummary(ctx context.Context, dir string, client *summaryClient, tpl summaryTemplate, progress progressFunc) (summaryFile, error) {
	out := summaryFile{
		Schema:       summarySchema,
		Template:     tpl.ID,
		TemplateName: tpl.Name,
		Model:        client.model,
		BaseURL:      client.baseURL,
		CreatedAt:    time.Now(),
	}
	raw, err := os.ReadFile(filepath.Join(dir, "transcript.json"))
	if err != nil {
		out.Error = "no transcript to summarize: " + err.Error()
		return out, errors.New(out.Error)
	}
	sum := sha256.Sum256(raw)
	out.TranscriptHash = hex.EncodeToString(sum[:])

	var tf transcriptFile
	if err := json.Unmarshal(raw, &tf); err != nil {
		out.Error = "read transcript: " + err.Error()
		return out, errors.New(out.Error)
	}
	input, warnings := renderSummaryInput(tf)
	out.Warnings = warnings
	if strings.TrimSpace(input) == "" {
		out.Error = "the transcript has no recognized speech"
		return out, errors.New(out.Error)
	}
	report(progress, 1, "Waiting for the summary")
	text, err := client.complete(ctx, tpl, input)
	if err != nil {
		out.Error = err.Error()
		return out, err
	}
	out.Text = text
	return out, nil
}

// renderSummaryInput turns the transcript into compact lines for the model.
// It does not include the per-segment device or model metadata.
func renderSummaryInput(t transcriptFile) (string, []string) {
	var b strings.Builder
	var warnings []string
	var used int
	lastStart := int64(0)
	truncated := false
	for _, seg := range t.Segments {
		text := strings.TrimSpace(seg.Text)
		if text == "" {
			continue
		}
		speaker := strings.TrimSpace(seg.Speaker)
		if speaker == "" {
			speaker = speakerFor(seg.Origin)
		}
		line := fmt.Sprintf("[%s] %s: %s\n", formatClock(seg.StartMs), speaker, text)
		n := utf8.RuneCountInString(line)
		if used+n > maxSummaryInputRunes {
			truncated = true
			break
		}
		b.WriteString(line)
		used += n
		lastStart = seg.StartMs
	}
	if truncated {
		warnings = append(warnings, fmt.Sprintf("The transcript was truncated at %s because it is very long.", formatClock(lastStart)))
	}
	return b.String(), warnings
}

// writeSummary replaces summary.json atomically and writes summary.md when
// there is text to show.
func writeSummary(dir string, s summaryFile) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "summary.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "summary.json")); err != nil {
		return err
	}
	if strings.TrimSpace(s.Text) == "" {
		return nil
	}
	md := filepath.Join(dir, "summary.md.tmp")
	if err := os.WriteFile(md, []byte(renderSummaryMarkdown(s)), 0o644); err != nil {
		return err
	}
	return os.Rename(md, filepath.Join(dir, "summary.md"))
}

func renderSummaryMarkdown(s summaryFile) string {
	text := strings.TrimSpace(s.Text)
	if text == "" {
		return ""
	}
	return text + "\n"
}

func readSummary(dir string) (summaryFile, error) {
	var s summaryFile
	data, err := os.ReadFile(filepath.Join(dir, "summary.json"))
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

// summaryStale reports whether the stored summary was made from a different
// transcript, for example after a re-transcription or a speaker rename.
func summaryStale(dir string, s summaryFile) bool {
	if s.TranscriptHash == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(dir, "transcript.json"))
	if err != nil {
		return false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]) != s.TranscriptHash
}

// summaryClient is a bare OpenAI-compatible chat completions client.
type summaryClient struct {
	baseURL string
	apiKey  string
	model   string
	http    *http.Client
}

func newSummaryClient(cfg summaryConfig) *summaryClient {
	return &summaryClient{
		baseURL: strings.TrimSpace(cfg.BaseURL),
		apiKey:  strings.TrimSpace(cfg.APIKey),
		model:   strings.TrimSpace(cfg.Model),
		http:    &http.Client{Timeout: summaryRequestTimeout},
	}
}

func (c *summaryClient) endpoint() string {
	base := strings.TrimRight(c.baseURL, "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

const maxSummaryResponseBytes = 4 << 20

func (c *summaryClient) complete(ctx context.Context, tpl summaryTemplate, transcript string) (string, error) {
	body, err := json.Marshal(chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: tpl.Prompt},
			{Role: "user", Content: transcript},
		},
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(), strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("call the summary endpoint: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSummaryResponseBytes))
	if err != nil {
		return "", fmt.Errorf("read the summary response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fmt.Errorf("summary endpoint returned %s: %s", resp.Status, providerError(data))
	}

	var parsed chatResponse
	if err := json.Unmarshal(data, &parsed); err != nil {
		return "", fmt.Errorf("summary endpoint returned unexpected JSON: %s", bodySnippet(data))
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return "", fmt.Errorf("summary endpoint error: %s", parsed.Error.Message)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("summary endpoint returned no choices: %s", bodySnippet(data))
	}
	text := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if text == "" {
		return "", errors.New("summary endpoint returned an empty summary")
	}
	return text, nil
}

func providerError(data []byte) string {
	var parsed chatResponse
	if json.Unmarshal(data, &parsed) == nil && parsed.Error != nil && parsed.Error.Message != "" {
		return parsed.Error.Message
	}
	return bodySnippet(data)
}

func bodySnippet(data []byte) string {
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "no response body"
	}
	runes := []rune(s)
	if len(runes) > 300 {
		s = string(runes[:300]) + "..."
	}
	return s
}
