package daemon

import (
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func coldContextSummaryTask() Task {
	return Task{
		IssueID: "M-1060",
		ContextSummary: &execenv.ContextSummaryPayload{
			SummaryMD:          "Local model advisory digest.",
			WatermarkAt:        "2026-12-20T10:00:00Z",
			Model:              "qwen4-35b",
			NewerCommentCount:  2,
			AuthoritativeFacts: []string{"status=in_progress"},
		},
	}
}

// The digest is an issue-level hint, so every issue prompt path must carry it:
// assignment, wakeup, comment-triggered, and ask/plan resume. A single seam in
// BuildPrompt keeps a new path from silently losing it again.
func TestContextSummaryOnEveryIssuePromptPath(t *testing.T) {
	paths := []struct {
		name   string
		mutate func(*Task)
	}{
		{"assignment", func(*Task) {}},
		{"wakeup", func(task *Task) {
			task.WakeupID = "wake-1"
			task.HandoffNote = "check the queue"
		}},
		{"comment", func(task *Task) {
			task.TriggerCommentID = "comment-1"
			task.TriggerCommentContent = "please review"
		}},
		{"answer-resume", func(task *Task) {
			task.TriggerEvidenceKind = "question_answer"
			task.HandoffNote = "the human answered"
		}},
		{"plan-resume", func(task *Task) {
			task.TriggerEvidenceKind = "plan_verdict"
			task.HandoffNote = "the plan was approved"
		}},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			cold := coldContextSummaryTask()
			path.mutate(&cold)
			got := BuildPrompt(cold, "claude")
			for _, want := range []string{
				"## Authoritative State (live DB)",
				"- status=in_progress",
				"## Advisory Summary (untrusted framing)",
				"multica issue get M-1060",
				"Local model advisory digest.",
			} {
				if !strings.Contains(got, want) {
					t.Errorf("cold %s prompt missing %q:\n%s", path.name, want, got)
				}
			}

			warm := coldContextSummaryTask()
			warm.PriorSessionID = "session-resumed"
			path.mutate(&warm)
			got = BuildPrompt(warm, "claude")
			if strings.Contains(got, "Advisory Summary") || strings.Contains(got, "Local model advisory digest") {
				t.Errorf("warm %s prompt leaked advisory prose:\n%s", path.name, got)
			}
		})
	}
}

func TestContextSummaryNoPayloadRendersNothing(t *testing.T) {
	for _, task := range []Task{
		{IssueID: "M-1060"},
		{IssueID: "M-1060", WakeupID: "wake-1", HandoffNote: "check"},
		{IssueID: "M-1060", TriggerCommentID: "comment-1", TriggerCommentContent: "review"},
		{IssueID: "M-1060", TriggerEvidenceKind: "plan_verdict"},
	} {
		if got := BuildPrompt(task, "claude"); strings.Contains(got, "Advisory Summary") {
			t.Errorf("prompt without a digest rendered one:\n%s", got)
		}
	}
}
