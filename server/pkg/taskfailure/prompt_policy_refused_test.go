package taskfailure

import (
	"strings"
	"testing"
)

const promptPolicyRefusedSample = "⚠️ Freebuff did not send this message to the model. " +
	"It breaks the usage policy (Driven by another agent): it reads as a job " +
	"handed over by another agent or an unattended script."

// TestPromptPolicyRefusedCompletion matches the real refusal verbatim: the
// issue's acceptance criterion is a stubbed refusal reply (no live Freebuff
// call) classifying as failed with prompt_policy_refused.
func TestPromptPolicyRefusedCompletion(t *testing.T) {
	if !PromptPolicyRefusedCompletion(promptPolicyRefusedSample) {
		t.Fatal("the verbatim Freebuff usage-policy refusal must classify")
	}
	// Case-insensitive: the witness is matched against lowered text.
	if !PromptPolicyRefusedCompletion(strings.ToUpper(promptPolicyRefusedSample)) {
		t.Fatal("the refusal must classify regardless of case")
	}
}

// TestPromptPolicyRefusedCompletionRejectsPartialWitnesses pins the
// composite requirement: neither half alone names the refusal, so neither
// alone may classify.
func TestPromptPolicyRefusedCompletionRejectsPartialWitnesses(t *testing.T) {
	for name, output := range map[string]string{
		"first half only":  "Freebuff did not send this message to the model, sorry.",
		"second half only": "This breaks the usage policy (Driven by another agent).",
		"bare policy talk": "Please review our usage policy before continuing.",
		"empty":            "",
		"whitespace":       "   \n ",
	} {
		if PromptPolicyRefusedCompletion(output) {
			t.Fatalf("%s must not classify as a usage-policy refusal", name)
		}
	}
}

// TestPromptPolicyRefusedCompletionLengthCap is the negative acceptance
// criterion: an ordinary agent reply that only QUOTES the refusal text is a
// real result and must stay completed. The cap is what separates the two —
// the real refusal is a standalone notice, a quoting reply is a longer text
// that embeds it.
func TestPromptPolicyRefusedCompletionLengthCap(t *testing.T) {
	quoting := "Here is what the provider said when I tried the Freebuff tier: " +
		quote(promptPolicyRefusedSample) + " I then proceeded with the " +
		"alternative approach described below in detail. " + strings.Repeat("x", 200)
	if len(quoting) <= promptPolicyRefusedOutputMaxLen {
		t.Fatalf("test setup: quoting reply must exceed the cap, got %d bytes", len(quoting))
	}
	if PromptPolicyRefusedCompletion(quoting) {
		t.Fatal("a long reply quoting the refusal must not classify")
	}

	atCap := promptPolicyRefusedSample
	if len(atCap) > promptPolicyRefusedOutputMaxLen {
		t.Fatalf("test setup: verbatim refusal (%d bytes) must fit the cap", len(atCap))
	}
	if !PromptPolicyRefusedCompletion(atCap) {
		t.Fatal("the verbatim refusal must classify within the cap")
	}
}

func quote(s string) string {
	return "“" + s + "”"
}
