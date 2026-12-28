package askplanmcp

import (
	"testing"
)

func toolNames(tools []map[string]any) map[string]bool {
	out := make(map[string]bool, len(tools))
	for _, t := range tools {
		if name, ok := t["name"].(string); ok {
			out[name] = true
		}
	}
	return out
}

func TestWakeAwareTools(t *testing.T) {
	s := New(nil, Scope{}, nil)

	t.Run("default omits wake tools", func(t *testing.T) {
		t.Setenv(WakeToolsModeEnv, "")
		t.Setenv(NoIssueToolsEnv, "")
		names := toolNames(s.wakeAwareTools())
		if !names["ask"] || !names["plan"] {
			t.Fatalf("expected ask and plan, got %v", names)
		}
		if names["wake_orchestrator"] || names["orchestrator_wake_batch"] {
			t.Fatalf("unexpected wake tools when unset: %v", names)
		}
	})

	t.Run("worker exposes wake_orchestrator only", func(t *testing.T) {
		t.Setenv(WakeToolsModeEnv, "worker")
		t.Setenv(NoIssueToolsEnv, "")
		names := toolNames(s.wakeAwareTools())
		if !names["wake_orchestrator"] || names["orchestrator_wake_batch"] {
			t.Fatalf("worker tool set mismatch: %v", names)
		}
	})

	t.Run("orchestrator run_only exposes batch tool without ask/plan", func(t *testing.T) {
		t.Setenv(WakeToolsModeEnv, "orchestrator")
		t.Setenv(NoIssueToolsEnv, "1")
		names := toolNames(s.wakeAwareTools())
		if !names["orchestrator_wake_batch"] {
			t.Fatalf("missing orchestrator_wake_batch: %v", names)
		}
		if names["ask"] || names["plan"] || names["wake_orchestrator"] {
			t.Fatalf("unexpected tools on non-issue orchestrator run: %v", names)
		}
	})
}
