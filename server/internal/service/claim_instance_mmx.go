package service

// M-916 S5 (fork-owned): generational daemon instance stamps. All MMX
// state lives in the fork-owned mmx_agent_task_instance table
// (queries/mmx_task_instance.sql); upstream agent.sql / task.go carry only
// the minimal hooks that call into this file.

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// claimInstanceIDContextKey carries the claiming daemon's ephemeral
// per-process instance id from the claim handlers into
// claimTaskWithOutcome, which stamps it via stampClaimInstanceMMX.
// Context-carried (rather than a new parameter on every Claim* signature)
// because the claim entry points are shared with many existing
// callers/tests that claim without an instance.
type claimInstanceIDContextKey struct{}

// WithClaimInstanceID returns a context whose claims are stamped with the
// given daemon instance id. An invalid UUID stamps nothing (legacy rows).
func WithClaimInstanceID(ctx context.Context, instanceID pgtype.UUID) context.Context {
	if !instanceID.Valid {
		return ctx
	}
	return context.WithValue(ctx, claimInstanceIDContextKey{}, instanceID)
}

func claimInstanceIDFromContext(ctx context.Context) pgtype.UUID {
	if v, ok := ctx.Value(claimInstanceIDContextKey{}).(pgtype.UUID); ok {
		return v
	}
	return pgtype.UUID{}
}

// stampClaimInstanceMMX records the claiming instance for a just-claimed
// task inside the claim transaction. A no-op when the claim carried no
// instance (older daemons, internal claims).
func (s *TaskService) stampClaimInstanceMMX(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue) error {
	instanceID := claimInstanceIDFromContext(ctx)
	if !instanceID.Valid {
		return nil
	}
	return qtx.StampMMXTaskInstance(ctx, db.StampMMXTaskInstanceParams{
		TaskID:     task.ID,
		InstanceID: instanceID,
		RuntimeID:  task.RuntimeID,
	})
}

// otherInstanceDispatchedMMX lists dispatched, never-started tasks on the
// given runtimes that were stamped by an instance other than the requesting
// daemon's. During a blue-green rollout the predecessor does not know its
// successor exists, so its immediate undelivered-claim recovery must never
// redeliver work the successor just dispatched (double execution); the
// owner generation redelivers its own, and registration-time orphan
// recovery deals with a stamped task whose owner is actually dead. A
// requester without an instance id keeps legacy behaviour (no holdback).
func (s *TaskService) otherInstanceDispatchedMMX(ctx context.Context, runtimeIDs []pgtype.UUID) []pgtype.UUID {
	requester := claimInstanceIDFromContext(ctx)
	if !requester.Valid || len(runtimeIDs) == 0 {
		return nil
	}
	rows, err := s.Queries.ListMMXDispatchedTaskInstances(ctx, runtimeIDs)
	if err != nil {
		slog.Warn("other-instance dispatched lookup failed; recovery proceeds without holdback", "error", err)
		return nil
	}
	var out []pgtype.UUID
	for _, row := range rows {
		if row.InstanceID.Valid && row.InstanceID != requester {
			out = append(out, row.TaskID)
		}
	}
	return out
}

// excludeOtherInstanceDispatchedMMX folds every dispatched task stamped by
// another instance into a recovery report's held list. On a batch recovery
// claim that held list is shared, so those tasks are held back from BOTH
// step-2a immediate recovery and the same poll's time-based stale reclaim
// (step 2 receives the held list as ExcludeTaskIds). Claims carrying no
// recovery report have no held list, so their stale reclaim is not held
// back: once its window has passed the claim is presumed lost regardless
// of owner, and restampRedeliveredMMX moves the stamp to the reclaiming
// instance.
func (s *TaskService) excludeOtherInstanceDispatchedMMX(ctx context.Context, recovery *UndeliveredClaimRecovery) {
	if recovery == nil {
		return
	}
	recovery.HeldTaskIDs = append(recovery.HeldTaskIDs, s.otherInstanceDispatchedMMX(ctx, recovery.RuntimeIDs)...)
}

// restampRedeliveredMMX moves the instance stamp of redelivered tasks to
// the redelivering daemon. Without it the stamp keeps naming the original
// claiming generation, and a later generation's recover-orphans would fail
// a task the current generation is actively running. Best-effort: the
// redelivery already committed upstream, so a stamp failure must not lose
// the task response — it only reopens the stale-stamp window.
func (s *TaskService) restampRedeliveredMMX(ctx context.Context, tasks []db.AgentTaskQueue) {
	instanceID := claimInstanceIDFromContext(ctx)
	if !instanceID.Valid {
		return
	}
	for _, task := range tasks {
		if err := s.Queries.StampMMXTaskInstance(ctx, db.StampMMXTaskInstanceParams{
			TaskID:     task.ID,
			InstanceID: instanceID,
			RuntimeID:  task.RuntimeID,
		}); err != nil {
			slog.Warn("restamp redelivered task instance failed", "task_id", task.ID.String(), "error", err)
		}
	}
}

// RecoverOrphanedTasksForRuntimeAlive is the M-916 generational guard over
// RecoverOrphanedTasksForRuntime: tasks stamped with one of
// aliveInstanceIDs belong to a daemon instance the caller has probed alive
// (e.g. <gen> still draining while <gen+1> registers) and are NOT failed.
// Unstamped tasks and tasks of any other instance fail exactly as the
// legacy query fails them; a nil/empty alive list is the legacy behaviour.
func (s *TaskService) RecoverOrphanedTasksForRuntimeAlive(ctx context.Context, runtimeID pgtype.UUID, aliveInstanceIDs []pgtype.UUID) ([]db.AgentTaskQueue, error) {
	alive := make(map[string]struct{}, len(aliveInstanceIDs))
	for _, id := range aliveInstanceIDs {
		if id.Valid {
			alive[id.String()] = struct{}{}
		}
	}
	return s.terminateTasksInTx(ctx, func(qtx *db.Queries) ([]db.AgentTaskQueue, error) {
		rows, err := qtx.ListMMXActiveTaskInstances(ctx, runtimeID)
		if err != nil {
			return nil, err
		}
		var orphans []pgtype.UUID
		for _, row := range rows {
			// A live predecessor generation may own a task even when it
			// carries no instance stamp (older daemons, internal claims, or
			// a stamp that predates the generational guard). Failing such a
			// task while a predecessor is still live would kill work that
			// generation is actively running, so spare unstamped tasks
			// whenever a live predecessor has been reported. Stamped tasks
			// are spared only for instances reported alive, so a task owned
			// by a demonstrably dead instance is still recovered.
			if !row.InstanceID.Valid {
				if len(alive) > 0 {
					continue
				}
			} else if _, ok := alive[row.InstanceID.String()]; ok {
				continue
			}
			orphans = append(orphans, row.TaskID)
		}
		if len(orphans) == 0 {
			return nil, nil
		}
		failed, err := qtx.FailMMXTasksByID(ctx, orphans)
		if err != nil {
			return nil, err
		}
		// Best-effort stamp cleanup; a leftover row for a terminal task is
		// filtered out by every reader's status predicate.
		_ = qtx.DeleteMMXTaskInstances(ctx, orphans)
		return failed, nil
	})
}

// HeldTaskIDsWithAliveMMX extends a daemon's held_task_ids with dispatched
// tasks on the given runtimes that a probed-alive predecessor instance
// claimed. Without this, a successor's undelivered-claim recovery would
// redeliver the predecessor's dispatched tasks while it is still running
// them. On any lookup failure the held list is returned unchanged (legacy
// behaviour; the time-based stale reclaim remains the backstop).
func (s *TaskService) HeldTaskIDsWithAliveMMX(ctx context.Context, runtimeIDs, held, aliveInstanceIDs []pgtype.UUID) []pgtype.UUID {
	if len(aliveInstanceIDs) == 0 || len(runtimeIDs) == 0 {
		return held
	}
	alive := make(map[string]struct{}, len(aliveInstanceIDs))
	for _, id := range aliveInstanceIDs {
		if id.Valid {
			alive[id.String()] = struct{}{}
		}
	}
	rows, err := s.Queries.ListMMXDispatchedTaskInstances(ctx, runtimeIDs)
	if err != nil {
		slog.Warn("held_task_ids alive merge lookup failed; using daemon list as-is", "error", err)
		return held
	}
	seen := make(map[string]struct{}, len(held))
	for _, id := range held {
		seen[id.String()] = struct{}{}
	}
	out := held
	for _, row := range rows {
		// An unstamped dispatched task may belong to a live predecessor
		// generation (older daemons / internal claims). Hold it back too
		// whenever a live predecessor has been reported, so the successor's
		// undelivered-claim recovery cannot redeliver work that generation
		// is still running.
		if row.InstanceID.Valid {
			if _, ok := alive[row.InstanceID.String()]; !ok {
				continue
			}
		} else if len(alive) == 0 {
			continue
		}
		if _, dup := seen[row.TaskID.String()]; dup {
			continue
		}
		seen[row.TaskID.String()] = struct{}{}
		out = append(out, row.TaskID)
	}
	return out
}
