package service

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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

// M-916 review point 3: (b) a predecessor's immediate undelivered-claim
// recovery must not redeliver a task stamped by its successor instance —
// the predecessor cannot know the successor is alive, so the server holds
// other-instance stamped tasks back from step-2a recovery. (a) Once the
// time-based stale reclaim legitimately redelivers the task to a new
// instance, the stamp moves with it, so a later recover-orphans spares the
// task the new owner is actually running.
func TestMMXImmediateRecoveryHoldsBackOtherInstanceAndStaleReclaimRestamps(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	taskID := f.insertTask(t, "dispatched")
	inst1 := util.MustParseUUID("44444444-5555-6666-7777-888888888888")
	inst2 := util.MustParseUUID("55555555-6666-7777-8888-999999999999")
	ctx := context.Background()

	if _, err := f.pool.Exec(ctx, `INSERT INTO mmx_agent_task_instance (task_id, instance_id, runtime_id)
		VALUES ($1, $2, $3)`, taskID, util.UUIDToString(inst1), util.UUIDToString(f.runtimeID)); err != nil {
		t.Fatalf("stamp inst1: %v", err)
	}
	stampOf := func() string {
		t.Helper()
		var got string
		if err := f.pool.QueryRow(ctx, `SELECT instance_id FROM mmx_agent_task_instance WHERE task_id = $1`, taskID).Scan(&got); err != nil {
			t.Fatalf("read stamp: %v", err)
		}
		return got
	}

	// Fresh dispatch: only immediate recovery could take it, and inst2's
	// recovery must be held back from inst1's stamped task.
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET dispatched_at = now(),
		first_dispatched_at = now(), prepare_lease_expires_at = now() + interval '1 minute' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("freshen dispatch: %v", err)
	}
	ctx2 := WithClaimInstanceID(ctx, inst2)
	got, _, err := f.svc.ClaimTasksForRuntimesWithRecovery(ctx2, []pgtype.UUID{f.runtimeID}, 5, &UndeliveredClaimRecovery{
		RuntimeIDs:  []pgtype.UUID{f.runtimeID},
		HeldTaskIDs: []pgtype.UUID{},
	})
	if err != nil {
		t.Fatalf("immediate recovery claim: %v", err)
	}
	for _, task := range got {
		if util.UUIDToString(task.ID) == taskID {
			t.Fatal("immediate recovery redelivered an other-instance stamped task to inst2")
		}
	}
	if stampOf() != util.UUIDToString(inst1) {
		t.Fatalf("stamp after held-back recovery = %s, want inst1 %s", stampOf(), util.UUIDToString(inst1))
	}

	// Age past the stale-reclaim window: inst2's plain claim reclaims it
	// (time-based reclaim is not held back) and the stamp moves to inst2.
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET dispatched_at = now() - interval '2 minutes',
		prepare_lease_expires_at = now() - interval '1 second' WHERE id = $1`, taskID); err != nil {
		t.Fatalf("age dispatch: %v", err)
	}
	svc2 := NewTaskService(db.New(f.pool), f.pool, nil, events.New())
	got, _, err = svc2.ClaimTasksForRuntimes(ctx2, []pgtype.UUID{f.runtimeID}, 5)
	if err != nil {
		t.Fatalf("stale reclaim claim: %v", err)
	}
	found := false
	for _, task := range got {
		if util.UUIDToString(task.ID) == taskID {
			found = true
		}
	}
	if !found {
		t.Fatalf("stale reclaim did not redeliver %s to inst2 (got %v)", taskID, taskIDStrings(got))
	}
	if stampOf() != util.UUIDToString(inst2) {
		t.Fatalf("stamp after stale reclaim = %s, want inst2 %s", stampOf(), util.UUIDToString(inst2))
	}
}

// M-916 review point 3(a), singular path: ClaimTaskForRuntime's stale
// reclaim must restamp the task to the reclaiming instance.
func TestMMXSingularStaleReclaimRestamps(t *testing.T) {
	f := newClaimDecisionFixture(t, 5)
	taskID := f.insertTask(t, "dispatched")
	inst1 := util.MustParseUUID("66666666-7777-8888-9999-000000000000")
	inst2 := util.MustParseUUID("77777777-8888-9999-0000-111111111111")
	ctx := context.Background()

	if _, err := f.pool.Exec(ctx, `INSERT INTO mmx_agent_task_instance (task_id, instance_id, runtime_id)
		VALUES ($1, $2, $3)`, taskID, util.UUIDToString(inst1), util.UUIDToString(f.runtimeID)); err != nil {
		t.Fatalf("stamp inst1: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET first_dispatched_at = now() WHERE id = $1`, taskID); err != nil {
		t.Fatalf("set first_dispatched_at: %v", err)
	}

	claimed, err := f.svc.ClaimTaskForRuntime(WithClaimInstanceID(ctx, inst2), f.runtimeID)
	if err != nil {
		t.Fatalf("singular stale reclaim: %v", err)
	}
	if claimed == nil || util.UUIDToString(claimed.ID) != taskID {
		t.Fatalf("singular claim = %v, want reclaimed %s", claimed, taskID)
	}
	var stamped string
	if err := f.pool.QueryRow(ctx, `SELECT instance_id FROM mmx_agent_task_instance WHERE task_id = $1`, taskID).Scan(&stamped); err != nil {
		t.Fatalf("read stamp: %v", err)
	}
	if stamped != util.UUIDToString(inst2) {
		t.Fatalf("stamp after singular reclaim = %s, want inst2 %s", stamped, util.UUIDToString(inst2))
	}
}
