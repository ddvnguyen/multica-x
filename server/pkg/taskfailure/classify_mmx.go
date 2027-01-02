package taskfailure

import "strings"

// IsProviderMessageContentRejection reports whether an agent error is the
// provider rejecting a malformed chat-completions message whose `content`
// field is empty or otherwise invalid, e.g.
//
//	INVALID_REQUEST: ... [invalid_value] Invalid value for 'messages[5].content':
//	The contents of the message, either a string or a non-empty array of
//	content parts, or null on an assistant message only.
//
// Such a failure is a property of the (tier, model) combination the run
// landed on, so it cools the member and fails over to the next tier instead
// of terminating the task. Fork-owned (M-1294).
func IsProviderMessageContentRejection(raw string) bool {
	if raw == "" {
		return false
	}
	lower := strings.ToLower(raw)
	if !strings.Contains(lower, "invalid value for") {
		return false
	}
	if !strings.Contains(lower, "messages") {
		return false
	}
	if !strings.Contains(lower, "content") {
		return false
	}
	// Require a message locator so a generic "invalid value for 'content'"
	// complaint does not trip this rule.
	if !strings.Contains(lower, "messages[") && !strings.Contains(lower, "messages.") {
		return false
	}
	return true
}

// mmxClassify runs the Freebuff rules plus the M-1294 provider
// messages[].content rejection rule, returning "" when none match so the
// upstream classifier keeps handling the text. Fork-owned so classify.go's
// diff stays limited to an existing fork-added call site.
func mmxClassify(lower string) Reason {
	if reason, ok := classifyFreebuffError(lower); ok {
		return reason
	}
	if IsProviderMessageContentRejection(lower) {
		return ReasonAgentModelNotFoundOrUnavailable
	}
	return ""
}
