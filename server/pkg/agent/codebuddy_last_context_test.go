package agent

// M-935: the result event carries the run total (across turns, up to 25M),
// not the last request's context. LastContextTokens must keep the last
// assistant-turn value so the 264K session-gate ceiling does not force every
// multi-turn run fresh.

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCodebuddyLastContextKeepsLastTurn(t *testing.T) {
	first := &codebuddyUsage{InputTokens: 100, OutputTokens: 1, CacheReadInputTokens: 200, CacheCreationInputTokens: 10}
	second := &codebuddyUsage{InputTokens: 30, OutputTokens: 1, CacheReadInputTokens: 60, CacheCreationInputTokens: 5}
	assistant := func(id string, u *codebuddyUsage) json.RawMessage {
		return mustMarshal(t, map[string]any{
			"type": "assistant", "parent_tool_use_id": "",
			"message": map[string]any{"id": id, "role": "assistant", "model": "m",
				"usage": u,
				"content": []any{
					map[string]any{"type": "text", "text": "visible text"},
					map[string]any{"type": "tool_use", "id": "tool_" + id, "name": "Read", "input": map[string]string{"file_path": "fixture.txt"}},
				}},
		})
	}
	// A run total far above the last turn's context.
	result := mustMarshal(t, map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"result": "done", "model": "m",
		"usage": map[string]any{
			"input_tokens": 25000000, "output_tokens": 99,
			"cache_read_input_tokens": 0, "cache_creation_input_tokens": 0,
		},
		"modelUsage": map[string]any{
			"m": map[string]any{
				"inputTokens": 25000000, "outputTokens": 99,
				"cacheReadInputTokens": 0, "cacheCreationInputTokens": 0,
			},
		},
	})
	backend := codebuddyUsageFixtureBackend(t,
		[]json.RawMessage{assistant("msg_a", first), assistant("msg_b", second)}, result, false)
	got := executeCodebuddyUsageFixtureWithOptions(t, backend, 2, ExecOptions{Timeout: 5 * time.Second})
	if got.Status != "completed" {
		t.Fatalf("status = %q, want completed: %s", got.Status, got.Error)
	}
	// Last turn: 30 + 60 + 5 = 95. The 25M run total must not leak in.
	if got.LastContextTokens != 95 {
		t.Fatalf("LastContextTokens = %d, want 95 (last assistant turn, not the run total)", got.LastContextTokens)
	}
}

func TestCodebuddyLastContextZeroWithoutTurns(t *testing.T) {
	result := mustMarshal(t, map[string]any{
		"type": "result", "subtype": "success", "is_error": false,
		"result": "done", "model": "m",
		"usage": map[string]any{
			"input_tokens": 25000000, "output_tokens": 99,
			"cache_read_input_tokens": 0, "cache_creation_input_tokens": 0,
		},
	})
	backend := codebuddyUsageFixtureBackend(t, nil, result, false)
	got := executeCodebuddyUsageFixtureWithOptions(t, backend, 0, ExecOptions{Timeout: 5 * time.Second})
	if got.Status != "completed" {
		t.Fatalf("status = %q, want completed: %s", got.Status, got.Error)
	}
	if got.LastContextTokens != 0 {
		t.Fatalf("LastContextTokens = %d, want 0 (no assistant turn measured)", got.LastContextTokens)
	}
}
