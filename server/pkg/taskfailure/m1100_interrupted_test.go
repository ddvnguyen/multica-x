package taskfailure

import "testing"

// M-1100: a DSH turn closed as interrupted (process exited mid-turn /
// restart recovery) must classify as process_failure, never unknown.
func TestM1100ClassifyInterrupted(t *testing.T) {
	t.Parallel()
	cases := []string{
		"DSH process exited before this turn finished (interrupted)",
		"turn interrupted by restart recovery",
		"INTERRUPTED: session 15d8e7c3 closed",
	}
	for _, input := range cases {
		if got := Classify(input); got != ReasonAgentProcessFailure {
			t.Errorf("Classify(%q) = %s, want %s", input, got, ReasonAgentProcessFailure)
		}
		for _, legacy := range []string{string(ReasonAgentUnknown), "agent_error", "agent_error.unknown"} {
			if got := NormalizeDaemonReason(legacy, input); got != ReasonAgentProcessFailure {
				t.Errorf("NormalizeDaemonReason(%s, %q) = %s, want %s", legacy, input, got, ReasonAgentProcessFailure)
			}
		}
	}
}
