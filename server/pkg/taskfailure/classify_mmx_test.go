package taskfailure

import "testing"

func TestClassifyProviderMessageContentRejection(t *testing.T) {
	err := "INVALID_REQUEST: ... [invalid_value] Invalid value for 'messages[5].content': The contents of the message, either a string or a non-empty array of content parts, or null on an assistant message only."
	got := Classify(err)
	if got != ReasonAgentModelNotFoundOrUnavailable {
		t.Fatalf("Classify = %q, want %q", got, ReasonAgentModelNotFoundOrUnavailable)
	}
}
