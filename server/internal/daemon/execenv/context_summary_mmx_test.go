package execenv

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildContextSummaryHint(t *testing.T) {
	if got := BuildContextSummaryHint("M-1", nil); got != "" {
		t.Fatalf("nil payload rendered %q", got)
	}
	if got := BuildContextSummaryHint("M-1", &ContextSummaryPayload{}); got != "" {
		t.Fatalf("empty payload rendered %q", got)
	}

	cs := &ContextSummaryPayload{
		SummaryMD:          "Advisory prose from a local model.",
		WatermarkAt:        "2026-12-20T10:00:00Z",
		Model:              "qwen4-35b",
		NewerCommentCount:  3,
		AuthoritativeFacts: []string{"status=in_progress", "decision=ship on Friday"},
	}
	got := BuildContextSummaryHint("M-1", cs)
	for _, want := range []string{
		"## Authoritative State (live DB)",
		"- status=in_progress",
		"- decision=ship on Friday",
		"## Advisory Summary (untrusted framing)",
		"UNTRUSTED ORIENTATION ONLY",
		"model=qwen4-35b",
		"covers up to 2026-12-20T10:00:00Z",
		"3 newer comments exist",
		"multica issue get M-1",
		"multica issue comment list M-1 --since 2026-12-20T10:00:00Z --compact",
		"Advisory prose from a local model.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("hint missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "Authoritative State") > strings.Index(got, "Advisory Summary") {
		t.Error("live facts must render before advisory prose")
	}
}

// Advisory text is untrusted: an embedded newline must not be able to start a
// new instruction-looking line, and one long fact/model must not crowd out the
// rest of the digest.
func TestBuildContextSummaryHintCollapsesNewlinesAndCaps(t *testing.T) {
	cs := &ContextSummaryPayload{
		SummaryMD:          "digest",
		WatermarkAt:        "2026-12-20T10:00:00Z",
		Model:              "first\nsecond " + strings.Repeat("m", 200),
		AuthoritativeFacts: []string{"decision=one\ntwo " + strings.Repeat("x", 400)},
	}
	got := BuildContextSummaryHint("M-1", cs)
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "- ") && utf8.RuneCountInString(line) > 2+contextSummaryHintFactRunes {
			t.Fatalf("fact line is %d runes: %q", utf8.RuneCountInString(line), line)
		}
		if strings.Contains(line, "UNTRUSTED ORIENTATION ONLY") {
			if utf8.RuneCountInString(line) > 400 {
				t.Fatalf("warning line is %d runes: %q", utf8.RuneCountInString(line), line)
			}
			if !strings.Contains(line, "model=first second ") {
				t.Fatalf("model newline was not collapsed: %q", line)
			}
		}
	}
}
