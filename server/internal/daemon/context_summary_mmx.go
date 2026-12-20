package daemon

import (
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// appendContextSummaryHint adds the M-1060 two-layer digest to every issue
// prompt path - assignment, wakeup, comment-triggered and ask/plan resume -
// from one seam. The server only fills ContextSummary on a cold claim, so a
// warm resumed session (PriorSessionID set) never reaches this block.
func appendContextSummaryHint(body string, task Task) string {
	if task.IssueID == "" || task.ContextSummary == nil || task.PriorSessionID != "" {
		return body
	}
	hint := execenv.BuildContextSummaryHint(task.IssueID, task.ContextSummary)
	if hint == "" {
		return body
	}
	if !strings.HasSuffix(body, "\n\n") {
		body += "\n"
	}
	return body + hint
}
