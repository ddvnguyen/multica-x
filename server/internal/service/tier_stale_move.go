package service

// M-897: move stale tier-stamped rows onto free tiers.
//
// A task stamped on a tier at enqueue keeps that runtime stamp while the
// tier fills up behind it (shared runtimes: other agents' runs consume the
// host cap or the member quota). ClaimAgentTask only claims rows for the
// polled runtime, and the M-351 restamp sweep only handles runtime-less
// (parked) rows — so a stamped row waits behind its full runtime even when
// another tier has a free slot. Live case: 4 Engineer tasks pinned on
// local-qwen4 (dsh at cap) while zen-deepseek-free and muse-spark-1-3 on
// opencode showed free slots.
//
// After the bounded park window (tierParkTimeout, the same 10m the Owner
// approved for queue waits) a still-queued auto row whose stamped slot is
// full is re-resolved and moved to the best tier with capacity. Explicit
// picks (tier_explicit, preset) named their tier and are exempt — same rule
// as the runtimeless restamp. Rows whose stamp still has capacity never move
// (no churn on tasks about to be claimed), and a re-resolve that lands back
// on the same tier+member is a no-op write.

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// staleStampedMoveCutoff is the enqueue age past which a queued tier-stamped
// row becomes eligible to move. It reuses the bounded park window so a task
// gets the same grace on its stamped tier that a parked task gets before the
// fallback/fail-fast path.
func (s *TaskService) staleStampedMoveCutoff() time.Time {
	return time.Now().Add(-s.tierParkTimeout())
}

// RestampStaleStampedTierTasks is the M-897 capacity-freed sweep: every
// runtime-stamped queued row that waited past the bounded window gets one
// re-resolve per pass, one row per agent, oldest first. Moved rows are
// broadcast + daemon-woken on their new runtime like any fresh enqueue;
// rows whose stamp still has capacity, or with no better tier available,
// stay queued for the next trigger. Returns the moved rows for tests.
func (s *TaskService) RestampStaleStampedTierTasks(ctx context.Context) []db.AgentTaskQueue {
	pending, err := s.Queries.ListStaleStampedTierTasks(ctx, pgtype.Timestamptz{Time: s.staleStampedMoveCutoff(), Valid: true})
	if err != nil {
		slog.Warn("stale tier move sweep: list failed", "error", err)
		return nil
	}
	var moved []db.AgentTaskQueue
	for _, task := range pending {
		row, ok := s.moveStaleStampedTierTask(ctx, task)
		if !ok {
			continue
		}
		moved = append(moved, row)
		slog.Info("stale tier move sweep: task moved",
			"task_id", util.UUIDToString(row.ID),
			"runtime_id", util.UUIDToString(row.RuntimeID),
			"agent_id", util.UUIDToString(row.AgentID),
		)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, row)
		s.NotifyTaskEnqueued(ctx, row)
	}
	return moved
}

// RestampStaleStampedTierTasksForWorkspace is the workspace-scoped sweep,
// run on offline->online flips. Shares the per-row path with the global
// sweep so both triggers move identically.
func (s *TaskService) RestampStaleStampedTierTasksForWorkspace(ctx context.Context, workspaceID string) []db.AgentTaskQueue {
	wsUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		return nil
	}
	pending, qerr := s.Queries.ListStaleStampedTierTasksForWorkspace(ctx, db.ListStaleStampedTierTasksForWorkspaceParams{
		WorkspaceID: wsUUID,
		OlderThan:   pgtype.Timestamptz{Time: s.staleStampedMoveCutoff(), Valid: true},
	})
	if qerr != nil {
		slog.Warn("stale tier move sweep: workspace list failed", "error", qerr)
		return nil
	}
	var moved []db.AgentTaskQueue
	for _, task := range pending {
		row, ok := s.moveStaleStampedTierTask(ctx, task)
		if !ok {
			continue
		}
		moved = append(moved, row)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, row)
		s.NotifyTaskEnqueued(ctx, row)
	}
	return moved
}

// moveStaleStampedTierTask re-resolves one stale queued row and moves it when
// its stamped slot is full but another tier has capacity. Returns false when
// the row stays where it is.
func (s *TaskService) moveStaleStampedTierTask(ctx context.Context, task db.AgentTaskQueue) (db.AgentTaskQueue, bool) {
	// Explicit picks and preset picks named their tier; only auto rows move.
	if task.TierExplicit || taskPresetPick(task) {
		return task, false
	}
	if !task.TierID.Valid || !task.RuntimeID.Valid {
		return task, false
	}
	agent, err := s.Queries.GetAgent(ctx, task.AgentID)
	if err != nil {
		return task, false
	}
	// A stamp that still has a free slot stays: the task is claimable where
	// it sits and hopping runtimes would only race the claim.
	if s.staleStampHasCapacity(ctx, agent, task) {
		return task, false
	}
	res, sameTier, ok := s.reResolveStampedTierTask(ctx, agent, task)
	if !ok || sameTier {
		return task, false
	}
	moved, merr := s.Queries.MoveQueuedTierTask(ctx, db.MoveQueuedTierTaskParams{
		ID:                    task.ID,
		RuntimeID:             res.runtimeID,
		ModelOverride:         res.modelOverride,
		ThinkingLevelOverride: res.thinkingLevel,
		ServiceTierOverride:   res.serviceTier,
		TierID:                res.tierID,
		TierMemberID:          res.memberID,
		TierQualityFallback:   res.qualityFallback,
		TierQualityUnverified: res.qualityUnverified,
		PresetFallbackReason:  res.presetFallbackReason,
		OldRuntimeID:          task.RuntimeID,
	})
	if merr != nil {
		if errors.Is(merr, pgx.ErrNoRows) {
			// A concurrent claim or restamp won the row; it is no longer
			// a queued stamped row, so there is nothing to move.
			return task, false
		}
		slog.Warn("stale tier move failed: task stays queued",
			"task_id", util.UUIDToString(task.ID), "error", merr)
		return task, false
	}
	return moved, true
}

// staleStampHasCapacity reports whether the task's stamped slot can take it
// right now, using the same shared formula the resolver and the claim fence
// use (member quota vs host cap). Unknown rows fail closed as "no capacity"
// so a row we cannot evaluate becomes a move candidate rather than stuck.
func (s *TaskService) staleStampHasCapacity(ctx context.Context, agent db.Agent, task db.AgentTaskQueue) bool {
	if task.TierMemberID.Valid {
		member, err := s.Queries.GetModelTierMember(ctx, task.TierMemberID)
		if err != nil || !member.RuntimeID.Valid {
			return false
		}
		rt, rerr := s.Queries.GetAgentRuntime(ctx, member.RuntimeID)
		if rerr != nil {
			return false
		}
		free, ferr := MemberFreeSlots(ctx, s.Queries, member, rt)
		return ferr == nil && free > 0
	}
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID:          task.TierID,
		WorkspaceID: agent.WorkspaceID,
	})
	if err != nil || !tier.RuntimeID.Valid {
		return false
	}
	rt, rerr := s.Queries.GetAgentRuntime(ctx, tier.RuntimeID)
	if rerr != nil {
		return false
	}
	free, ferr := LegacyTierFreeSlots(ctx, s.Queries, tier, rt)
	return ferr == nil && free > 0
}

// reResolveStampedTierTask runs the same resolution the restamp path uses —
// role-aware, with the task issue's difficulty context — and reports whether
// the fresh pick is the row's current tier+member (no move needed). The third
// result is false when no tier has capacity: the row stays queued.
func (s *TaskService) reResolveStampedTierTask(ctx context.Context, agent db.Agent, task db.AgentTaskQueue) (tierResolution, bool, bool) {
	var none tierResolution
	sameTier := func(res tierResolution) bool {
		if util.UUIDToString(res.tierID) != util.UUIDToString(task.TierID) {
			return false
		}
		return util.UUIDToString(res.memberID) == util.UUIDToString(task.TierMemberID)
	}
	var issueProps []byte
	if task.IssueID.Valid {
		if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
			issueProps = issue.Properties
		}
	}
	// M-499 slice 2: a parked Role row re-authorizes the Role; the same
	// applies to a stale stamped Role row. Auto rows keep the M-662 soft
	// thread preference so the tier is not lost on retry.
	if roleRunEnabled(ctx, s, agent) {
		override := TierTriggerOverride{Requester: task.OriginatorUserID}
		override.ThreadCommentID = task.TriggerCommentID
		if comment, cerr := s.Queries.GetComment(ctx, task.TriggerCommentID); cerr == nil && comment.AuthorType == "member" {
			override.ThreadAuthorID = comment.AuthorID
		}
		res, _, queuedOnly, rerr := s.applyRoleTierResolution(ctx, agent, agent.WorkspaceID, task.IssueID, issueProps, override)
		if rerr != nil || queuedOnly {
			return none, false, false
		}
		return res, sameTier(res), true
	}
	if !agent.UseTiers {
		return none, false, false
	}
	res, err := s.resolveAgentTierForIssue(ctx, agent, task.IssueID, issueProps)
	if err != nil {
		return none, false, false
	}
	return res, sameTier(res), true
}
