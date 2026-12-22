package daemon

import (
	"strings"
	"testing"
)

// TestReconciliationBlockPresentOnFailoverReplacements pins M-1100: a
// failover replacement whose claim carried reconciliation_note renders
// the block on every prompt path (assignment, comment, wakeup, chat —
// all routed through perTurnContextBlocks), exactly once.
func TestReconciliationBlockPresentOnFailoverReplacements(t *testing.T) {
	t.Parallel()

	const note = "The previous turn was interrupted by a DSH process exit (prior session sess-1). Unfinished tool calls have unknown outcomes: bash (call-9). Verify the state of these calls before repeating any side-effecting operation; do not assume they did or did not run."

	tasks := map[string]Task{
		"assignment": {IssueID: "issue-1", ReconciliationNote: note},
		"comment":    {IssueID: "issue-1", ReconciliationNote: note, TriggerCommentID: "c1", TriggerCommentContent: "fix it"},
		"wakeup":     {IssueID: "issue-1", ReconciliationNote: note, WakeupID: "w1", HandoffNote: "retry"},
		"chat":       {IssueID: "issue-1", ReconciliationNote: note, ChatSessionID: "chat-1", ChatMessage: "fix it"},
	}
	for name, task := range tasks {
		out := BuildPrompt(task, "claude")
		if got := strings.Count(out, "## Reconciliation needed (previous turn interrupted)"); got != 1 {
			t.Errorf("%s prompt carries %d reconciliation blocks, want exactly 1:\n%s", name, got, out)
		}
		if !strings.Contains(out, note) {
			t.Errorf("%s prompt does not render the reconciliation note:\n%s", name, out)
		}
	}
}

// TestReconciliationBlockAbsentOnOrdinaryRuns pins that ordinary runs —
// including claims from servers that predate the field — render nothing.
func TestReconciliationBlockAbsentOnOrdinaryRuns(t *testing.T) {
	t.Parallel()

	for name, task := range map[string]Task{
		"plain assignment": {IssueID: "issue-1"},
		"plain comment":    {IssueID: "issue-1", TriggerCommentID: "c1", TriggerCommentContent: "look"},
		"plain wakeup":     {IssueID: "issue-1", WakeupID: "w1", HandoffNote: "tick"},
		"plain chat":       {IssueID: "issue-1", ChatSessionID: "chat-1", ChatMessage: "hi"},
	} {
		if out := BuildPrompt(task, "claude"); strings.Contains(out, "Reconciliation needed") {
			t.Errorf("%s prompt must not carry a reconciliation block:\n%s", name, out)
		}
	}
}
