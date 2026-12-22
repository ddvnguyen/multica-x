package handler

import (
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestTaskToResponseReconciliationNote pins the M-1100 claim mapping: a
// task whose context carries reconciliation_note surfaces it on the wire
// (the daemon renders it into the replacement's prompt); an ordinary
// task does not.
func TestTaskToResponseReconciliationNote(t *testing.T) {
	stamped := taskToResponse(db.AgentTaskQueue{
		Context: []byte(`{"reconciliation_note":"verify bash (call-9) first"}`),
	}, "ws")
	if stamped.ReconciliationNote != "verify bash (call-9) first" {
		t.Fatalf("ReconciliationNote = %q, want the stamped note", stamped.ReconciliationNote)
	}
	plain := taskToResponse(db.AgentTaskQueue{
		Context: []byte(`{"failover_attempt":2}`),
	}, "ws")
	if plain.ReconciliationNote != "" {
		t.Fatalf("plain task ReconciliationNote = %q, want empty", plain.ReconciliationNote)
	}
}
