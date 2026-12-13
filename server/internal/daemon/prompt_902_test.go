package daemon

import (
	"strings"
	"testing"
)

// M-902: the inline Owner quote is capped so verbatim quotes cannot re-bloat
// Layer 2 on every turn, while the full text stays in the DB / CLI.
func TestExcerptOwnerQuote902(t *testing.T) {
	t.Parallel()
	if got := excerptOwnerQuote(""); got != "" {
		t.Errorf("empty quote = %q, want empty", got)
	}
	if got := excerptOwnerQuote("  Ship   it\nFriday.  "); got != "Ship it Friday." {
		t.Errorf("whitespace collapse = %q, want single-spaced", got)
	}
	short := "Do the simple thing."
	if got := excerptOwnerQuote(short); got != short {
		t.Errorf("short quote = %q, want verbatim", got)
	}
	exact := strings.Repeat("a", ownerQuoteExcerptRunes)
	if got := excerptOwnerQuote(exact); got != exact {
		t.Errorf("200-char quote must pass through uncut (len %d)", len(got))
	}
	long := strings.Repeat("b", ownerQuoteExcerptRunes+50)
	got := excerptOwnerQuote(long)
	if len([]rune(got)) != ownerQuoteExcerptRunes+1 || !strings.HasSuffix(got, "…") {
		t.Errorf("long quote excerpt len = %d, want %d with ellipsis", len([]rune(got)), ownerQuoteExcerptRunes+1)
	}
	if !strings.HasPrefix(got, strings.Repeat("b", ownerQuoteExcerptRunes)) {
		t.Errorf("excerpt must keep the leading 200 chars verbatim")
	}
}

func TestDecisionPromptLineOwnerQuote902(t *testing.T) {
	t.Parallel()
	with := buildIssueDecisionRecordsBlock(Task{IssueID: "issue-1", DecisionRecords: []DecisionRecordData{{
		ID: "dr-1", Problem: "which ship", Decided: "ship Friday", Scope: "issue",
		OwnerQuote: "Yes — ship Friday, the demo is Monday.",
	}}})
	if !strings.Contains(with, "— Owner: \"Yes — ship Friday, the demo is Monday.\"") {
		t.Errorf("bounded Owner excerpt missing from decision block:\n%s", with)
	}
	without := buildIssueDecisionRecordsBlock(Task{IssueID: "issue-1", DecisionRecords: []DecisionRecordData{{
		ID: "dr-1", Problem: "which ship", Decided: "ship Friday", Scope: "issue",
	}}})
	if strings.Contains(without, "Owner:") {
		t.Errorf("decision without a quote must not render an Owner suffix:\n%s", without)
	}
}
