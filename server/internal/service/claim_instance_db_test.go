package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
)

// M-916 S5a: a claim stamps the claiming daemon's instance id, and
// recover-orphans spares rows stamped with a still-alive instance while
// failing everything else exactly as before.
func TestClaimInstanceStampAndAliveRecover(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	taskID := f.insertTask(t, "queued")
	instanceID := util.MustParseUUID("11111111-2222-3333-4444-555555555555")

	ctx := WithClaimInstanceID(context.Background(), instanceID)
	claimed, err := f.svc.ClaimTaskForRuntime(ctx, f.runtimeID)
	if err != nil {
		t.Fatalf("ClaimTaskForRuntime: %v", err)
	}
	if claimed == nil {
		t.Fatal("ClaimTaskForRuntime returned nil, want the queued task")
	}
	if util.UUIDToString(claimed.ID) != taskID {
		t.Fatalf("claimed task = %s, want %s", util.UUIDToString(claimed.ID), taskID)
	}
	if !claimed.InstanceID.Valid || util.UUIDToString(claimed.InstanceID) != util.UUIDToString(instanceID) {
		t.Fatalf("claimed.InstanceID = %+v, want %s", claimed.InstanceID, util.UUIDToString(instanceID))
	}

	// The owning instance is reported alive (predecessor generation still
	// draining): nothing is orphan-failed.
	failed, err := f.svc.RecoverOrphanedTasksForRuntimeAlive(context.Background(), f.runtimeID, []pgtype.UUID{instanceID})
	if err != nil {
		t.Fatalf("RecoverOrphanedTasksForRuntimeAlive: %v", err)
	}
	if len(failed) != 0 {
		t.Fatalf("alive recover failed %d tasks, want 0", len(failed))
	}
	var status string
	if err := f.pool.QueryRow(context.Background(), `SELECT status FROM agent_task_queue WHERE id = $1`, taskID).Scan(&status); err != nil {
		t.Fatalf("read task status: %v", err)
	}
	if status != "dispatched" {
		t.Fatalf("task status after alive recover = %q, want dispatched", status)
	}

	// No alive instances: legacy behaviour fails the stamped task too.
	failed, err = f.svc.RecoverOrphanedTasksForRuntimeAlive(context.Background(), f.runtimeID, nil)
	if err != nil {
		t.Fatalf("RecoverOrphanedTasksForRuntimeAlive(nil): %v", err)
	}
	if len(failed) != 1 || util.UUIDToString(failed[0].ID) != taskID {
		t.Fatalf("empty-alive recover failed %v, want only %s", failed, taskID)
	}
}
