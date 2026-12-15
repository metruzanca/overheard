package overheard

import (
	"html"
	"regexp"
	"strings"
)

var (
	markdownHeading   = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	markdownRule      = regexp.MustCompile(`^\s*(?:-{3,}|\*{3,}|_{3,})\s*$`)
	markdownBullet    = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	markdownNumber    = regexp.MustCompile(`^(\s*)(\d+)[.)]\s+(.*)$`)
	markdownLink      = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	markdownBoldStar  = regexp.MustCompile(`\*\*(.+?)\*\*`)
	markdownBoldUnder = regexp.MustCompile(`__(.+?)__`)
	markdownItalic    = regexp.MustCompile(`\*([^*\n]+)\*`)
	markdownItalicUnd = regexp.MustCompile(`(^|[^A-Za-z0-9])_([^_\n]+)_([^A-Za-z0-9]|$)`)
	markdownStrike    = regexp.MustCompile(`~~(.+?)~~`)
)

// renderSummaryMarkup turns AI-written Markdown into Pango markup for the
// summary pane. It escapes all source text first, then adds the small set of
// styles GtkTextBuffer understands.
func renderSummaryMarkup(md string) string {
	md = strings.ReplaceAll(md, "\r\n", "\n")
	md = strings.ReplaceAll(md, "\r", "\n")
	var out strings.Builder
	inCode := false
	for _, line := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inCode = !inCode
			if !inCode {
				out.WriteString("\n")
			}
			continue
		}
		if inCode {
			// Keep leading indentation visible inside monospace code lines.
			lead := len(line) - len(strings.TrimLeft(line, " \t"))
			prefix := strings.ReplaceAll(line[:lead], "\t", "    ")
			prefix = strings.ReplaceAll(prefix, " ", "\u00a0")
			out.WriteString("<tt>")
			out.WriteString(html.EscapeString(prefix + line[lead:]))
			out.WriteString("</tt>\n")
			continue
		}
		if trimmed == "" {
			out.WriteString("\n")
			continue
		}
		if m := markdownHeading.FindStringSubmatch(line); m != nil {
			level := len(m[1])
			content := renderMarkdownInline(m[2])
			switch {
			case level <= 2:
				out.WriteString(`<span size="x-large" weight="bold">` + content + `</span>`)
			case level == 3:
				out.WriteString(`<span size="large" weight="bold">` + content + `</span>`)
			default:
				out.WriteString(`<b>` + content + `</b>`)
			}
			out.WriteString("\n")
			continue
		}
		if markdownRule.MatchString(line) {
			out.WriteString("<span alpha=\"40%\">──────────</span>\n")
			continue
		}
		if m := markdownBullet.FindStringSubmatch(line); m != nil {
			indent := strings.Repeat("  ", len(m[1])/2)
			out.WriteString(indent + "• " + renderMarkdownInline(m[2]) + "\n")
			continue
		}
		if m := markdownNumber.FindStringSubmatch(line); m != nil {
			indent := strings.Repeat("  ", len(m[1])/2)
			out.WriteString(indent + m[2] + ". " + renderMarkdownInline(m[3]) + "\n")
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			out.WriteString(`<span foreground="#888888">▏ </span>` + renderMarkdownInline(quote) + "\n")
			continue
		}
		out.WriteString(renderMarkdownInline(line) + "\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

func renderMarkdownInline(text string) string {
	escaped := html.EscapeString(text)
	parts := strings.Split(escaped, "`")
	for i, part := range parts {
		if i%2 == 1 {
			parts[i] = "<tt>" + part + "</tt>"
			continue
		}
		parts[i] = renderMarkdownEmphasis(part)
	}
	return strings.Join(parts, "")
}

func renderMarkdownEmphasis(text string) string {
	text = markdownLink.ReplaceAllStringFunc(text, func(match string) string {
		m := markdownLink.FindStringSubmatch(match)
		label, url := m[1], m[2]
		if label == url {
			return `<span underline="single">` + label + `</span>`
		}
		return `<span underline="single">` + label + `</span> (` + url + `)`
	})
	text = markdownBoldStar.ReplaceAllString(text, `<b>$1</b>`)
	text = markdownBoldUnder.ReplaceAllString(text, `<b>$1</b>`)
	text = markdownStrike.ReplaceAllString(text, `<s>$1</s>`)
	text = markdownItalic.ReplaceAllString(text, `<i>$1</i>`)
	text = markdownItalicUnd.ReplaceAllString(text, `$1<i>$2</i>$3`)
	return text
}
