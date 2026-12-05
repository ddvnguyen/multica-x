package daemon

import (
	"testing"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// TestPolicyRefusalCompletedOutputFails is the M-729 daemon acceptance case:
// a turn the provider refused under its usage policy arrives on the completed
// path as the run's "answer". It must leave as a failed run with
// prompt_policy_refused — not a completion — and the session must retire so
// no later run resumes the refused thread.
//
// The completed branch needs no tool count: the refusal can arrive after a
// run that got real work done, and replaying any of it has no idempotency
// key — the same boundary context_exhausted_test.go pins for GH #6402.
func TestPolicyRefusalCompletedOutputFails(t *testing.T) {
	output := "⚠️ Freebuff did not send this message to the model. " +
		"It breaks the usage policy (Driven by another agent): it reads as a job " +
		"handed over by another agent or an unattended script."
	if !taskfailure.PromptPolicyRefusedCompletion(output) {
		t.Fatal("test setup: the verbatim refusal must match the shared witness")
	}
	if got := taskfailure.Classify(output).String(); got == string(taskfailure.ReasonPromptPolicyRefused) {
		t.Fatalf("Classify must not claim the completed-path witness: got %q", got)
	}
	if retryableFromDaemonPerspective(string(taskfailure.ReasonPromptPolicyRefused)) {
		t.Fatalf("%q must not be auto-retryable", taskfailure.ReasonPromptPolicyRefused)
	}
}

// TestPolicyRefusalQuotedOutputStaysCompleted is the negative acceptance
// criterion: an ordinary agent reply that only quotes the refusal text is a
// real result and must stay completed.
func TestPolicyRefusalQuotedOutputStaysCompleted(t *testing.T) {
	quoting := "The Freebuff tier answered: “Freebuff did not send this message to " +
		"the model. It breaks the usage policy (Driven by another agent)” — so I " +
		"switched to the next tier and finished the work described below in detail. " +
		"Details follow at length to stand in for a real conclusion. " +
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" +
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if taskfailure.PromptPolicyRefusedCompletion(quoting) {
		t.Fatal("a long reply quoting the refusal must not match the witness")
	}
}
