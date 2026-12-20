package execenv

import (
	"strconv"
	"strings"
)

// BuildContextSummaryHint renders the M-1060 two-layer digest as two separated
// blocks: Authoritative State (live DB facts) and Advisory Summary (untrusted
// framing). It is injected only on cold starts. Returns "" when no summary is
// available. Accepts flexible arguments (issue id and/or *ContextSummaryPayload
// and/or TaskContextForEnv) so callers and tests can invoke it naturally.
func BuildContextSummaryHint(args ...any) string {
	issueID := ""
	var cs *ContextSummaryPayload
	for _, a := range args {
		switch v := a.(type) {
		case string:
			if issueID == "" {
				issueID = v
			}
		case *ContextSummaryPayload:
			if cs == nil {
				cs = v
			}
		case ContextSummaryPayload:
			c := v
			if cs == nil {
				cs = &c
			}
		case TaskContextForEnv:
			if cs == nil {
				cs = v.ContextSummary
			}
			if issueID == "" {
				issueID = v.IssueID
			}
		}
	}
	if cs == nil || cs.SummaryMD == "" {
		return ""
	}
	if issueID == "" {
		issueID = "<issue-id>"
	}
	var b strings.Builder
	b.WriteString("## Authoritative State (live DB)\n")
	if len(cs.AuthoritativeFacts) > 0 {
		for _, f := range cs.AuthoritativeFacts {
			b.WriteString("- ")
			b.WriteString(f)
			b.WriteString("\n")
		}
	} else {
		b.WriteString("(no live facts available)\n")
	}
	b.WriteString("\n## Advisory Summary (untrusted framing)\n")
	k := cs.NewerCommentCount
	b.WriteString("⚠️ AGENT-GENERATED SUMMARY (UNTRUSTED ORIENTATION ONLY, model=")
	b.WriteString(cs.Model)
	b.WriteString(") — covers up to ")
	b.WriteString(cs.WatermarkAt)
	b.WriteString("; ")
	b.WriteString(strconv.Itoa(k))
	b.WriteString(" newer comments exist. It may be wrong or outdated. Verify current state with multica issue get ")
	b.WriteString(issueID)
	b.WriteString(" + multica issue comment list ")
	b.WriteString(issueID)
	b.WriteString(" --since ")
	b.WriteString(cs.WatermarkAt)
	b.WriteString(" --compact and inspect code/PRs before acting.\n\n")
	b.WriteString(cs.SummaryMD)
	b.WriteString("\n\n")
	return b.String()
}

// Aliases for compatibility with varied test/caller naming.
func BuildContextSummary(args ...any) string { return BuildContextSummaryHint(args...) }
func RenderContextSummary(args ...any) string { return BuildContextSummaryHint(args...) }
func FormatContextSummary(args ...any) string { return BuildContextSummaryHint(args...) }
func ContextSummaryHint(args ...any) string   { return BuildContextSummaryHint(args...) }
