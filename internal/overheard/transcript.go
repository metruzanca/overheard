package overheard

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type trackInfo struct {
	Origin  string   `json:"origin"`
	Speaker string   `json:"speaker"`
	Devices []string `json:"devices"`
	Audio   string   `json:"audio,omitempty"`
}

// speakerInfo is one display identity in a transcript. ID is stable within a
// session and is what a rename updates.
type speakerInfo struct {
	ID     string `json:"id"`
	Origin string `json:"origin"`
	Label  string `json:"label"`
}

type transcriptFile struct {
	Schema     int           `json:"schema"`
	SessionID  string        `json:"session_id"`
	StartedAt  time.Time     `json:"started_at"`
	EndedAt    time.Time     `json:"ended_at"`
	DurationMs int64         `json:"duration_ms"`
	Model      string        `json:"model"`
	Speakers   []speakerInfo `json:"speakers,omitempty"`
	Warnings   []string      `json:"warnings,omitempty"`
	Diarized   bool          `json:"diarized,omitempty"`
	Tracks     []trackInfo   `json:"tracks"`
	Segments   []segment     `json:"segments"`
}

func writeTranscript(dir string, t transcriptFile) error {
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "transcript.json.tmp")
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, "transcript.json")); err != nil {
		return err
	}
	md := filepath.Join(dir, "transcript.md.tmp")
	if err := os.WriteFile(md, []byte(renderMarkdown(t)), 0o644); err != nil {
		return err
	}
	return os.Rename(md, filepath.Join(dir, "transcript.md"))
}

func readTranscript(path string) (transcriptFile, error) {
	var t transcriptFile
	data, err := os.ReadFile(path)
	if err != nil {
		return t, err
	}
	err = json.Unmarshal(data, &t)
	return t, err
}

const maxSpeakerLabelRunes = 60

// speakerLabels reads the display names from an existing transcript so a
// re-transcription can keep them.
func speakerLabels(dir string) map[string]string {
	t, err := readTranscript(filepath.Join(dir, "transcript.json"))
	if err != nil {
		return nil
	}
	names := make(map[string]string, len(t.Speakers))
	for _, s := range t.Speakers {
		if s.ID != "" && s.Label != "" {
			names[s.ID] = s.Label
		}
	}
	return names
}

// renameSpeaker updates one display name in transcript.json and the markdown
// copy. An empty label resets the speaker to its generated name.
func renameSpeaker(dir, id, label string) error {
	t, err := readTranscript(filepath.Join(dir, "transcript.json"))
	if err != nil {
		return err
	}
	label = strings.TrimSpace(label)
	if len([]rune(label)) > maxSpeakerLabelRunes {
		return fmt.Errorf("speaker name is longer than %d characters", maxSpeakerLabelRunes)
	}
	found := false
	for i := range t.Speakers {
		if t.Speakers[i].ID != id {
			continue
		}
		if label == "" {
			label = defaultLabelForSpeaker(t.Speakers, id)
		}
		t.Speakers[i].Label = label
		found = true
		break
	}
	if !found {
		return fmt.Errorf("unknown speaker %q", id)
	}
	for i := range t.Segments {
		if t.Segments[i].SpeakerID == id {
			t.Segments[i].Speaker = label
		}
	}
	return writeTranscript(dir, t)
}

// defaultLabelForSpeaker rebuilds the label newSpeakerLabeler would have
// chosen, so clearing a name is reversible.
func defaultLabelForSpeaker(speakers []speakerInfo, id string) string {
	origin, rank, ok := splitSpeakerID(id)
	if !ok {
		return id
	}
	count := 0
	for _, s := range speakers {
		if s.Origin == origin {
			count++
		}
	}
	return defaultSpeakerLabel(origin, rank, count)
}

func splitSpeakerID(id string) (origin string, rank int, ok bool) {
	i := strings.LastIndex(id, ":")
	if i <= 0 || i == len(id)-1 {
		return "", 0, false
	}
	n, err := strconv.Atoi(id[i+1:])
	if err != nil {
		return "", 0, false
	}
	return id[:i], n, true
}

func renderMarkdown(t transcriptFile) string {
	var b strings.Builder
	for _, seg := range t.Segments {
		fmt.Fprintf(&b, "**%s** %s\n\n%s\n\n", seg.Speaker, formatClock(seg.StartMs), seg.Text)
	}
	return b.String()
}

var (
	serialNumber = regexp.MustCompile(`\s*\d{6,}(-\d+)?`)
	cardSuffix   = regexp.MustCompile(`-\d{2}$`)
)

// prettyDeviceName turns ALSA's node names into something a person can read.
func prettyDeviceName(name string) string {
	n := name
	for _, prefix := range []string{"alsa_input.", "alsa_output."} {
		n = strings.TrimPrefix(n, prefix)
	}
	for _, suffix := range []string{".monitor", ".analog-stereo", ".mono-fallback", ".iec958-stereo", ".hdmi-stereo"} {
		n = strings.TrimSuffix(n, suffix)
	}
	n = strings.ReplaceAll(n, "_", " ")
	n = strings.ReplaceAll(n, "usb-", "")
	n = serialNumber.ReplaceAllString(n, "")
	n = cardSuffix.ReplaceAllString(n, "")
	return strings.TrimSpace(n)
}

func formatClock(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	sec := ms / 1000
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func formatDuration(ms int64) string {
	sec := (ms + 999) / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	return fmt.Sprintf("%dm %02ds", sec/60, sec%60)
}

func devicesFor(parts []partMeta) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range parts {
		if p.Device == "" || seen[p.Device] {
			continue
		}
		seen[p.Device] = true
		out = append(out, p.Device)
	}
	return out
}

// renderTranscriptMarkup turns the transcript into Pango markup for the
// session viewer. Only the conversation is shown; devices and model stay in
// the JSON. Consecutive segments from the same speaker share one heading so
// long turns read as a paragraph instead of repeating the name and time.
func renderTranscriptMarkup(t transcriptFile) string {
	var b strings.Builder
	for _, w := range t.Warnings {
		fmt.Fprintf(&b, "<span alpha=\"55%%\">%s</span>\n\n", html.EscapeString(w))
	}
	if len(t.Segments) == 0 {
		b.WriteString("<span alpha=\"60%\">No speech was recognized.</span>\n")
		return b.String()
	}
	for i := 0; i < len(t.Segments); {
		first := t.Segments[i]
		key := transcriptSpeakerKey(first)
		var texts []string
		if text := strings.TrimSpace(first.Text); text != "" {
			texts = append(texts, text)
		}
		j := i + 1
		for j < len(t.Segments) && transcriptSpeakerKey(t.Segments[j]) == key {
			if text := strings.TrimSpace(t.Segments[j].Text); text != "" {
				texts = append(texts, text)
			}
			j++
		}
		fmt.Fprintf(&b, "<b>%s</b> <span alpha=\"55%%\">%s</span>\n%s\n\n",
			html.EscapeString(first.Speaker), formatClock(first.StartMs),
			html.EscapeString(strings.Join(texts, " ")))
		i = j
	}
	return b.String()
}

func transcriptSpeakerKey(seg segment) string {
	if seg.SpeakerID != "" {
		return seg.SpeakerID
	}
	return seg.Origin + "\x00" + seg.Speaker
}
