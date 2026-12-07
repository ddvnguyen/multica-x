package agent

import (
	"log/slog"
	"sync"
	"testing"
)

// assistantStepMessage builds a top-level assistant frame with the given
// message ID, model, and usage, the shape the CLI reports per message.
func assistantStepMessage(t *testing.T, id, model string, usage *claudeUsage) claudeSDKMessage {
	t.Helper()
	return claudeSDKMessage{
		Type: "assistant",
		Message: mustMarshal(t, claudeMessageContent{
			ID:    id,
			Role:  "assistant",
			Model: model,
			Content: []claudeContentBlock{
				{Type: "text", Text: "step output"},
			},
			Usage: usage,
		}),
	}
}

func stepTelemetryTurn(onStep func(StepTelemetry)) *claudeTurn {
	return &claudeTurn{
		backend:   &claudeBackend{cfg: Config{Logger: slog.Default()}},
		opts:      ExecOptions{OnStepTelemetry: onStep},
		msgCh:     make(chan Message, 16),
		usage:     make(map[string]TokenUsage),
		seenUsage: make(map[string]struct{}),
	}
}

func collectStepTelemetry() (func(StepTelemetry), *[]StepTelemetry, *sync.Mutex) {
	var mu sync.Mutex
	var got []StepTelemetry
	return func(s StepTelemetry) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, s)
	}, &got, &mu
}

// TestClaudeStepTelemetryEmitsOncePerUnseenID pins the M-784 fix: the dedup
// guard must be snapshotted before handleAssistantWithStream records the ID,
// so the first frame for an ID emits and a repeated frame (multi-chunk
// re-report of the same message ID and usage) does not.
func TestClaudeStepTelemetryEmitsOncePerUnseenID(t *testing.T) {
	t.Parallel()

	onStep, got, mu := collectStepTelemetry()
	turn := stepTelemetryTurn(onStep)
	usage := &claudeUsage{InputTokens: 100, OutputTokens: 20, CacheReadInputTokens: 500, CacheCreationInputTokens: 50}

	turn.handleMessage(assistantStepMessage(t, "msg-1", "claude-opus", usage))
	turn.handleMessage(assistantStepMessage(t, "msg-1", "claude-opus", usage))
	turn.handleMessage(assistantStepMessage(t, "msg-2", "claude-opus", usage))

	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 2 {
		t.Fatalf("emitted %d step events, want 2 (msg-1 once, msg-2 once)", len(*got))
	}
	first, second := (*got)[0], (*got)[1]
	if first.EventKind != "assistant" || first.Model != "claude-opus" {
		t.Fatalf("first event = %+v, want assistant/claude-opus", first)
	}
	if first.Usage.InputTokens != 100 || first.Usage.OutputTokens != 20 ||
		first.Usage.CacheReadTokens != 500 || first.Usage.CacheWriteTokens != 50 {
		t.Fatalf("first event usage = %+v, want per-step delta", first.Usage)
	}
	if want := int64(100 + 500 + 50); first.ContextTokens != want {
		t.Fatalf("first event context_tokens = %d, want %d", first.ContextTokens, want)
	}
	if first.StepIndex != 1 || second.StepIndex != 2 {
		t.Fatalf("step indexes = %d, %d, want 1, 2", first.StepIndex, second.StepIndex)
	}
}

// TestClaudeStepTelemetrySkipsSubagentAndEmptyUsage pins the two other emit
// gates: subagent frames (ParentToolUseID set) never emit, and frames whose
// usage carries no tokens are not counted by handleAssistantWithStream and
// must not emit either.
func TestClaudeStepTelemetrySkipsSubagentAndEmptyUsage(t *testing.T) {
	t.Parallel()

	onStep, got, mu := collectStepTelemetry()
	turn := stepTelemetryTurn(onStep)

	subagent := assistantStepMessage(t, "sub-1", "claude-opus",
		&claudeUsage{InputTokens: 100, OutputTokens: 20})
	subagent.ParentToolUseID = "tool-1"
	turn.handleMessage(subagent)

	turn.handleMessage(assistantStepMessage(t, "empty-1", "claude-opus", &claudeUsage{}))

	mu.Lock()
	defer mu.Unlock()
	if len(*got) != 0 {
		t.Fatalf("emitted %d step events, want 0 (subagent + empty usage)", len(*got))
	}
}
