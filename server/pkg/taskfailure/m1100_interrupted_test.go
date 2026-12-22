package taskfailure

import "testing"

// M-1100: a turn interrupted by a process exit classifies as
// turn_interrupted — but only on explicit witnesses. Bare "interrupted"
// substrings in unrelated text must not match, and generic process
// failures must stay process_failure.
func TestM1100ClassifyTurnInterrupted(t *testing.T) {
	t.Parallel()
	positives := []string{
		// Live @multica-ai/dsh-runtime frame error text.
		"DSH_TURN_FAILED: DSH turn ended with interrupted",
		// dsh backend crash fallback (state.result == nil).
		"dsh exited without a terminal result",
		"dsh process exited mid-turn (turn interrupted): dsh exited with error: signal: killed session_id=abc unfinished_tool_calls=[bash (call-1)]",
		"DSH process exited before this turn finished (interrupted)",
		"INTERRUPTED: session 15d8e7c3 closed",
	}
	for _, input := range positives {
		if got := Classify(input); got != ReasonAgentTurnInterrupted {
			t.Errorf("Classify(%q) = %s, want %s", input, got, ReasonAgentTurnInterrupted)
		}
		for _, legacy := range []string{string(ReasonAgentUnknown), "agent_error", "agent_error.unknown", string(ReasonAgentProcessFailure)} {
			if got := NormalizeDaemonReason(legacy, input); got != ReasonAgentTurnInterrupted {
				t.Errorf("NormalizeDaemonReason(%s, %q) = %s, want %s", legacy, input, got, ReasonAgentTurnInterrupted)
			}
		}
	}

	negatives := []struct {
		input string
		want  Reason
	}{
		{"user interrupted the stream", ReasonAgentUnknown},
		{"stream interrupted by network", ReasonAgentUnknown},
		{"the operation was interrupted by the user", ReasonAgentUnknown},
		{"agent exit status 1", ReasonAgentProcessFailure},
		{"panic: runtime error: invalid memory address", ReasonAgentProcessFailure},
	}
	for _, tc := range negatives {
		if got := Classify(tc.input); got != tc.want {
			t.Errorf("Classify(%q) = %s, want %s", tc.input, got, tc.want)
		}
		// An older daemon's unknown/process_failure label must not be
		// upgraded on a bare "interrupted" substring.
		if got := NormalizeDaemonReason(string(ReasonAgentUnknown), tc.input); got == ReasonAgentTurnInterrupted {
			t.Errorf("NormalizeDaemonReason(unknown, %q) upgraded to turn_interrupted, want no upgrade", tc.input)
		}
	}
}
