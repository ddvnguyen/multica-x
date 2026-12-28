package service

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestWakeOrchestratorInputValidate(t *testing.T) {
	in := WakeOrchestratorInput{
		IssueID:   mmxTestUUID(1),
		Kind:      WakeKindCheckCondition,
		Condition: "pr_green",
	}
	if err := in.Validate(); err != nil {
		t.Fatalf("valid input rejected: %v", err)
	}
	if in.Urgency != WakeUrgencyNextTick {
		t.Fatalf("default urgency = %q, want next_tick", in.Urgency)
	}
	if in.TimeoutMin != 60 {
		t.Fatalf("default timeout = %d, want 60", in.TimeoutMin)
	}

	bad := in
	bad.Kind = "bogus"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid kind")
	}
	bad = in
	bad.Condition = "  "
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for empty condition")
	}
	bad = in
	bad.Urgency = "asap"
	if err := bad.Validate(); err == nil {
		t.Fatal("expected error for invalid urgency")
	}
}

func TestFormatWakeBatchPayload(t *testing.T) {
	if got := FormatWakeBatchPayload(nil); got != "" {
		t.Fatalf("empty payload = %q", got)
	}
	got := FormatWakeBatchPayload([]WakeBatchItem{
		{ID: "i1", IssueID: "M-10", Kind: WakeKindUrgent, Urgency: WakeUrgencyNow, Condition: "ci_failed", CoalesceCount: 3, TimeoutMin: 60, Note: "check logs"},
		{ID: "i2", IssueID: "M-11", Kind: WakeKindHandoff, Urgency: WakeUrgencyNextTick, Condition: "ready", CoalesceCount: 1},
	})
	for _, want := range []string{"[ORCHESTRATOR WAKE BATCH] 2 item(s)", "M-10", "ci_failed", "coalesce=3", "check logs", "M-11", "orchestrator_wake_batch"} {
		if !strings.Contains(got, want) {
			t.Fatalf("payload missing %q:\n%s", want, got)
		}
	}
}

func TestIsOrchestratorWakeTask(t *testing.T) {
	if !IsOrchestratorWakeTask([]byte(`{"type":"mmx_orchestrator_wake","workspace_id":"ws1"}`)) {
		t.Fatal("expected true for mmx_orchestrator_wake context")
	}
	if IsOrchestratorWakeTask([]byte(`{"type":"quick_create"}`)) {
		t.Fatal("expected false for quick_create context")
	}
	if IsOrchestratorWakeTask(nil) {
		t.Fatal("expected false for nil context")
	}
}

func TestMergeUUIDSlices(t *testing.T) {
	u1 := mmxTestUUID(1)
	u2 := mmxTestUUID(2)
	u3 := mmxTestUUID(3)
	got := mergeUUIDSlices([]pgtype.UUID{u1, u2}, []pgtype.UUID{u2, u3})
	if len(got) != 3 {
		t.Fatalf("got %d uuids, want 3", len(got))
	}
}
