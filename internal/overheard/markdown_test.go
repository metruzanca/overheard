package overheard

import (
	"strings"
	"testing"
)

func TestRenderSummaryMarkupFormatsMarkdown(t *testing.T) {
	md := "# Overview\n\n" +
		"Ship **Friday** with *care* and `go test`.\n" +
		"- one\n" +
		"- two\n" +
		"1. first\n" +
		"```sh\nmake check\n```\n" +
		"> remember <script>\n" +
		"See [notes](https://example.com/a?x=1&y=2)."
	got := renderSummaryMarkup(md)
	for _, want := range []string{
		`<span size="x-large" weight="bold">Overview</span>`,
		`<b>Friday</b>`,
		`<i>care</i>`,
		`<tt>go test</tt>`,
		`• one`,
		`1. first`,
		`<tt>make check</tt>`,
		`remember &lt;script&gt;`,
		`<span underline="single">notes</span> (https://example.com/a?x=1&amp;y=2)`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("markup missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script>") {
		t.Errorf("raw HTML leaked into markup:\n%s", got)
	}
}

func TestRenderSummaryMarkupKeepsCodeLiteral(t *testing.T) {
	got := renderSummaryMarkup("Use `**not bold**` here.")
	if !strings.Contains(got, `<tt>**not bold**</tt>`) {
		t.Errorf("code span was formatted:\n%s", got)
	}
	if strings.Contains(got, "<b>") {
		t.Errorf("emphasis leaked into code span:\n%s", got)
	}
}
