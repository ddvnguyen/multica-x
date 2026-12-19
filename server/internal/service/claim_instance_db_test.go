package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// M-916 S5: a claim stamps the claiming daemon's instance id in the
// fork-owned mmx_agent_task_instance table, and recover-orphans spares
// rows stamped with a still-alive instance while failing everything else
// exactly as before.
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
	var stamped string
	if err := f.pool.QueryRow(context.Background(),
		`SELECT instance_id FROM mmx_agent_task_instance WHERE task_id = $1`, taskID).Scan(&stamped); err != nil {
		t.Fatalf("read mmx stamp: %v", err)
	}
	if stamped != util.UUIDToString(instanceID) {
		t.Fatalf("mmx stamp = %s, want %s", stamped, util.UUIDToString(instanceID))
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

// M-916 point 7: a successor's held_task_ids must include a probed-alive
// predecessor's dispatched tasks, or undelivered-claim recovery would
// redeliver them while the predecessor runs them.
func TestHeldTaskIDsWithAliveMMX(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	taskID := f.insertTask(t, "queued")
	// Second task needs its own issue (one pending task per issue+agent).
	otherIssue := f.fx.Issue(t, "held merge second issue")
	otherID := f.fx.Task(t, util.UUIDToString(f.agentID), testutil.Cols{
		"runtime_id": util.UUIDToString(f.runtimeID),
		"issue_id":   otherIssue,
		"status":     "queued",
	})
	aliveInstance := util.MustParseUUID("22222222-3333-4444-5555-666666666666")
	deadInstance := util.MustParseUUID("33333333-4444-5555-6666-777777777777")

	ctx := WithClaimInstanceID(context.Background(), aliveInstance)
	claimed, err := f.svc.ClaimTaskForRuntime(ctx, f.runtimeID)
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != taskID {
		t.Fatalf("claim alive task: claimed=%v err=%v", claimed, err)
	}
	ctx = WithClaimInstanceID(context.Background(), deadInstance)
	claimed, err = f.svc.ClaimTaskForRuntime(ctx, f.runtimeID)
	if err != nil || claimed == nil || util.UUIDToString(claimed.ID) != otherID {
		t.Fatalf("claim dead-instance task: claimed=%v err=%v", claimed, err)
	}

	held := f.svc.HeldTaskIDsWithAliveMMX(context.Background(),
		[]pgtype.UUID{f.runtimeID}, nil, []pgtype.UUID{aliveInstance})
	if len(held) != 1 || util.UUIDToString(held[0]) != taskID {
		t.Fatalf("held with alive = %v, want only %s", held, taskID)
	}
	// No alive list: held list untouched (legacy recovery).
	if got := f.svc.HeldTaskIDsWithAliveMMX(context.Background(), []pgtype.UUID{f.runtimeID}, nil, nil); len(got) != 0 {
		t.Fatalf("held without alive = %v, want empty", got)
	}
}
