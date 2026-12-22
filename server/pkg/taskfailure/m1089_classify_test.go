package taskfailure

import (
	"strings"
	"testing"
)

func TestM1089ClassifyBrokenPipeAndStreamIdleTimeout(t *testing.T) {
	t.Parallel()
	cases := []string{
		"send dsh execute command: write |1: broken pipe",
		"TIMEOUT: pi-ai stream idle timeout after 300000ms",
	}
	for _, input := range cases {
		if got := Classify(input); got != ReasonAgentProviderNetwork {
			t.Errorf("Classify(%q) = %s, want %s", input, got, ReasonAgentProviderNetwork)
		}
		for _, legacy := range []Reason{ReasonAgentUnknown, ReasonAgentProcessFailure, "agent_error"} {
			if got := NormalizeDaemonReason(legacy.String(), input); got != ReasonAgentProviderNetwork {
				t.Errorf("NormalizeDaemonReason(%s, %q) = %s, want %s", legacy, input, got, ReasonAgentProviderNetwork)
			}
		}
		// case-insensitive-ish: uppercased should still classify via Classify? Classify lowercases internally.
		if got := Classify(strings.ToUpper(input)); got != ReasonAgentProviderNetwork {
			t.Errorf("Classify(upper %q) = %s, want %s", input, got, ReasonAgentProviderNetwork)
		}
	}
}
