package taskfailure

import "strings"

// promptPolicyRefusedOutputMaxLen caps how long a reported-successful output
// can be and still be re-read as a usage-policy refusal. The real refusal
// (M-729: Freebuff declining an agent-driven job) is a terse standalone
// notice; an agent that did real work and then quotes or discusses the
// wording writes far more than this. Same rationale and same value as
// contextExhaustedOutputMaxLen and poisonedOutputMaxLen in the daemon — a
// miss costs the pre-fix behaviour, a false positive turns a real result
// into a failure and retires a healthy session.
const promptPolicyRefusedOutputMaxLen = 320

// PromptPolicyRefusedCompletion reports whether an output the agent runtime
// reported as a SUCCESSFUL final answer is really the provider telling us it
// refused the turn under its usage policy:
//
//	Freebuff did not send this message to the model. It breaks the usage
//	policy (Driven by another agent): ...
//
// (M-286, M-729). Both halves are required: the first names the refusal, the
// second names the policy. A bare "usage policy" mention in an agent's own
// answer matches nothing, and a long output that merely quotes the refusal
// (e.g. a code review discussing it) is a real result, not a refusal.
//
// Shared by the daemon's completed-output classifier and the server's
// /complete boundary so old daemons land on the same reason.
func PromptPolicyRefusedCompletion(output string) bool {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" || len(trimmed) > promptPolicyRefusedOutputMaxLen {
		return false
	}
	lowered := strings.ToLower(trimmed)
	return strings.Contains(lowered, "did not send this message to the model") &&
		strings.Contains(lowered, "driven by another agent")
}
