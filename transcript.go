package main

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type trackInfo struct {
	Origin  string   `json:"origin"`
	Speaker string   `json:"speaker"`
	Devices []string `json:"devices"`
	Audio   string   `json:"audio,omitempty"`
}

type transcriptFile struct {
	Schema     int         `json:"schema"`
	SessionID  string      `json:"session_id"`
	StartedAt  time.Time   `json:"started_at"`
	EndedAt    time.Time   `json:"ended_at"`
	DurationMs int64       `json:"duration_ms"`
	Model      string      `json:"model"`
	Tracks     []trackInfo `json:"tracks"`
	Segments   []segment   `json:"segments"`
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

func renderMarkdown(t transcriptFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Overheard, %s\n\n", t.StartedAt.Format("2006-01-02 15:04"))
	fmt.Fprintf(&b, "%s, %s\n\n", formatDuration(t.DurationMs), modelName)
	for _, tr := range t.Tracks {
		if len(tr.Devices) == 0 {
			continue
		}
		devices := make([]string, len(tr.Devices))
		for i, d := range tr.Devices {
			devices[i] = prettyDeviceName(d)
		}
		fmt.Fprintf(&b, "- **%s**: %s\n", tr.Speaker, strings.Join(devices, ", then "))
	}
	b.WriteString("\n")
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
// session viewer. The markdown file stays the portable artifact.
func renderTranscriptMarkup(t transcriptFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<span alpha=\"60%%\">%s, %s</span>\n\n", formatDuration(t.DurationMs), html.EscapeString(modelName))
	for _, tr := range t.Tracks {
		if len(tr.Devices) == 0 {
			continue
		}
		devices := make([]string, len(tr.Devices))
		for i, d := range tr.Devices {
			devices[i] = prettyDeviceName(d)
		}
		fmt.Fprintf(&b, "<span alpha=\"60%%\">%s: %s</span>\n", html.EscapeString(tr.Speaker), html.EscapeString(strings.Join(devices, ", then ")))
	}
	b.WriteString("\n")
	if len(t.Segments) == 0 {
		b.WriteString("<span alpha=\"60%\">No speech was recognized.</span>\n")
		return b.String()
	}
	for _, seg := range t.Segments {
		fmt.Fprintf(&b, "<b>%s</b> <span alpha=\"55%%\">%s</span>\n%s\n\n",
			html.EscapeString(seg.Speaker), formatClock(seg.StartMs), html.EscapeString(seg.Text))
	}
	return b.String()
}
