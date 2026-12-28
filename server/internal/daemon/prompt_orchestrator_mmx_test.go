package daemon

import (
	"strings"
	"testing"
)

func TestBuildPrompt_DirectOrchestratorWake(t *testing.T) {
	task := Task{
		ID:                    "01a20000-0000-7000-8000-000000000001",
		WakeToolsMode:         "orchestrator",
		OrchestratorWakeBatch: "[ORCHESTRATOR WAKE BATCH] 2 item(s)\n1. [now/urgent] issue=M-1208 condition=\"ci_failed\" coalesce=2",
	}
	got := BuildPrompt(task, "")
	for _, want := range []string{
		"Orchestrator processing a coalesced wake batch",
		"[ORCHESTRATOR WAKE BATCH] 2 item(s)",
		"M-1208",
		"ci_failed",
		"orchestrator_wake_batch",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("prompt missing %q:\n%s", want, got)
		}
	}
}

func TestBuildPrompt_DirectOrchestratorWakeEmptyBatch(t *testing.T) {
	task := Task{
		ID:            "01a20000-0000-7000-8000-000000000002",
		WakeToolsMode: "orchestrator",
	}
	got := BuildPrompt(task, "")
	if !strings.Contains(got, "No eligible pending wake items") {
		t.Fatalf("unexpected empty-batch prompt:\n%s", got)
	}
}
