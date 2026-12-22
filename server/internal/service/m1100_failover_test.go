package service

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// M-1100: eligibility is scoped to the explicit turn_interrupted reason.
// Generic process_failure must not fail over; explicit picks, attempt
// caps (retried), plain agents and mid-tool chat turns stay out.
func TestM1100TurnInterruptedFailoverEligibility(t *testing.T) {
	reason := taskfailure.ReasonAgentTurnInterrupted.String()
	tiered := db.AgentTaskQueue{TierID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true}}

	if !tierFailoverEligible(tiered, reason, false, false, true) {
		t.Fatal("zero-output turn_interrupted issue run should fail over")
	}
	if !tierFailoverEligible(tiered, reason, false, false, false) {
		t.Fatal("mid-tool turn_interrupted issue run should fail over (with reconciliation note)")
	}
	if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierExplicit = true }), reason, false, false, false) {
		t.Fatal("explicit tier pick must not fail over on turn_interrupted")
	}
	if tierFailoverEligible(tiered, reason, true, false, false) {
		t.Fatal("already-retried run must not fail over (attempt cap)")
	}
	if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierID = pgtype.UUID{} }), reason, false, false, false) {
		t.Fatal("plain agent must not fail over")
	}

	chat := withTier(tiered, func(q *db.AgentTaskQueue) { q.ChatSessionID = pgtype.UUID{Bytes: [16]byte{7}, Valid: true} })
	if tierFailoverEligible(chat, reason, false, false, false) {
		t.Fatal("mid-tool chat turn must not fail over (double-speak risk)")
	}
	if !tierFailoverEligible(chat, reason, false, false, true) {
		t.Fatal("zero-output chat turn should fail over")
	}

	autopilot := withTier(tiered, func(q *db.AgentTaskQueue) { q.AutopilotRunID = pgtype.UUID{Bytes: [16]byte{3}, Valid: true} })
	if !tierFailoverEligible(autopilot, reason, false, false, false) {
		t.Fatal("mid-tool turn_interrupted autopilot run should fail over")
	}

	// The blast-radius guard: generic process_failure (any provider's
	// exit status / panic) is NOT failover-eligible and NOT runtime-down.
	proc := taskfailure.ReasonAgentProcessFailure.String()
	if tierFailoverEligible(tiered, proc, false, false, false) {
		t.Fatal("generic process_failure must not fail over")
	}
	if tierRuntimeDownReasons[proc] {
		t.Fatal("process_failure must stay out of tierRuntimeDownReasons")
	}
	if !tierRuntimeDownReasons[reason] || tierResettingReasons[reason] || tierCooldownReasons[reason] {
		t.Fatal("turn_interrupted should be runtime-down only: failover-eligible, no reset horizon, no cooldown")
	}
}

// TestM1100TurnInterruptedEvidence pins the context contract: zero-output
// interrupts fail over clean (no keys); mid-tool interrupts carry a
// concrete note naming the session and unfinished calls; other reasons
// never get the keys.
func TestM1100TurnInterruptedEvidence(t *testing.T) {
	reason := taskfailure.ReasonAgentTurnInterrupted.String()

	clean := map[string]any{}
	applyTurnInterruptedEvidence(clean, reason, turnInterruptedEvidence{SessionID: "sess-1", ZeroOutput: true})
	if _, ok := clean["reconciliation_note"]; ok {
		t.Fatal("zero-output interrupt must not carry a reconciliation_note")
	}
	if _, ok := clean["unknown_outcomes"]; ok {
		t.Fatal("zero-output interrupt must not carry unknown_outcomes")
	}

	midTool := map[string]any{}
	applyTurnInterruptedEvidence(midTool, reason, turnInterruptedEvidence{
		SessionID:           "sess-1",
		UnfinishedToolCalls: []string{"bash (call-9)", "edit_file (call-10)"},
	})
	note, _ := midTool["reconciliation_note"].(string)
	for _, want := range []string{"sess-1", "bash (call-9)", "edit_file (call-10)", "unknown outcomes"} {
		if !strings.Contains(note, want) {
			t.Errorf("reconciliation_note %q missing %q", note, want)
		}
	}
	if midTool["unknown_outcomes"] != true {
		t.Errorf("unknown_outcomes = %v, want true", midTool["unknown_outcomes"])
	}
	if midTool["interrupted_session_id"] != "sess-1" {
		t.Errorf("interrupted_session_id = %v, want sess-1", midTool["interrupted_session_id"])
	}

	// Completed-tool crash: every call answered (nothing unfinished) but
	// the run was not proven zero-output — the note must still land and
	// warn that prior calls may have taken effect.
	completed := map[string]any{}
	applyTurnInterruptedEvidence(completed, reason, turnInterruptedEvidence{SessionID: "sess-2", ZeroOutput: false})
	note2, _ := completed["reconciliation_note"].(string)
	if !strings.Contains(note2, "sess-2") || !strings.Contains(note2, "may have occurred before the exit") {
		t.Errorf("completed-tool note %q must name the session and the may-have-occurred warning", note2)
	}
	if completed["unknown_outcomes"] != true {
		t.Errorf("completed-tool unknown_outcomes = %v, want true", completed["unknown_outcomes"])
	}
	if _, ok := completed["unfinished_tool_calls"]; ok {
		t.Errorf("completed-tool case must not stamp unfinished_tool_calls, got %v", completed["unfinished_tool_calls"])
	}

	// Sweeper/pre-upgrade shape: only a session id is known. ZeroOutput
	// defaults false, so the note still lands.
	sweeper := map[string]any{}
	applyTurnInterruptedEvidence(sweeper, reason, turnInterruptedEvidence{SessionID: "sess-3"})
	if _, ok := sweeper["reconciliation_note"]; !ok {
		t.Fatal("sweeper-shaped evidence must still carry a reconciliation_note")
	}

	other := map[string]any{}
	applyTurnInterruptedEvidence(other, taskfailure.ReasonAgentProviderQuotaLimit.String(), turnInterruptedEvidence{
		SessionID: "sess-1", UnfinishedToolCalls: []string{"bash (call-9)"},
	})
	if len(other) != 0 {
		t.Fatalf("non-interrupted reason must not stamp reconciliation keys, got %v", other)
	}
}

// TestM1100ReconciliationNoteTask pins the claim-side read of the stamped
// context key (the WasCorrectedTask precedent).
func TestM1100ReconciliationNoteTask(t *testing.T) {
	task := db.AgentTaskQueue{Context: []byte(`{"reconciliation_note":"verify call-9 first"}`)}
	if got := ReconciliationNoteTask(task); got != "verify call-9 first" {
		t.Fatalf("ReconciliationNoteTask = %q, want the stamped note", got)
	}
	if got := ReconciliationNoteTask(db.AgentTaskQueue{}); got != "" {
		t.Fatalf("ReconciliationNoteTask(empty) = %q, want empty", got)
	}
}
