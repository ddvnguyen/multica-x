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

// staleStampedMoveSweepLimit bounds one stale-stamped sweep pass so the 30s
// periodic tick cannot monopolise DB CPU on a large backlog. Rows are ordered
// priority DESC, created_at ASC, so the limit drops the least urgent rows.
const staleStampedMoveSweepLimit = 200

// RestampStaleStampedTierTasks is the M-897 capacity-freed sweep: every
// runtime-stamped queued row that waited past the bounded window gets one
// re-resolve per pass, oldest first. Moved rows are
// broadcast + daemon-woken on their new runtime like any fresh enqueue;
// rows whose stamp still has capacity, or with no better tier available,
// stay queued for the next trigger. Returns the moved rows for tests.
// Per-agent skip: once one row for an agent finds no capacity in this pass,
// the agent's remaining rows are skipped — later rows would resolve the same
// way and only burn resolution queries.
func (s *TaskService) RestampStaleStampedTierTasks(ctx context.Context) []db.AgentTaskQueue {
	pending, err := s.Queries.ListStaleStampedTierTasks(ctx, db.ListStaleStampedTierTasksParams{
		OlderThan: pgtype.Timestamptz{Time: s.staleStampedMoveCutoff(), Valid: true},
		LimitN:    staleStampedMoveSweepLimit,
	})
	if err != nil {
		slog.Warn("stale tier move sweep: list failed", "error", err)
		return nil
	}
	return s.moveStaleStampedBatch(ctx, pending)
}

// moveStaleStampedBatch moves each row of one sweep pass, skipping an agent's
// remaining rows once one of its rows found no capacity anywhere this pass —
// later rows would resolve the same way and only burn resolution queries.
func (s *TaskService) moveStaleStampedBatch(ctx context.Context, pending []db.AgentTaskQueue) []db.AgentTaskQueue {
	var moved []db.AgentTaskQueue
	noCapacityAgents := make(map[string]struct{})
	for _, task := range pending {
		agentKey := util.UUIDToString(task.AgentID)
		if _, skip := noCapacityAgents[agentKey]; skip {
			continue
		}
		row, outcome := s.moveStaleStampedTierTask(ctx, task)
		if outcome == staleMoveNoCapacity {
			noCapacityAgents[agentKey] = struct{}{}
			continue
		}
		if outcome != staleMoveMoved {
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
		LimitN:      staleStampedMoveSweepLimit,
	})
	if qerr != nil {
		slog.Warn("stale tier move sweep: workspace list failed", "error", qerr)
		return nil
	}
	return s.moveStaleStampedBatch(ctx, pending)
}

// staleMoveOutcome distinguishes why a stale stamped row stayed: it is still
// claimable on its stamp (or exempt/claimed), vs no tier anywhere has
// capacity. Only the latter short-circuits the agent's remaining rows.
type staleMoveOutcome int

const (
	staleMoveStay staleMoveOutcome = iota
	staleMoveMoved
	staleMoveNoCapacity
)

// moveStaleStampedTierTask re-resolves one stale queued row and moves it when
// its stamped slot is full but another tier has capacity.
func (s *TaskService) moveStaleStampedTierTask(ctx context.Context, task db.AgentTaskQueue) (db.AgentTaskQueue, staleMoveOutcome) {
	// Explicit picks and preset picks named their tier; only auto rows move.
	if task.TierExplicit || taskPresetPick(task) {
		return task, staleMoveStay
	}
	if !task.TierID.Valid || !task.RuntimeID.Valid {
		return task, staleMoveStay
	}
	agent, err := s.Queries.GetAgent(ctx, task.AgentID)
	if err != nil {
		return task, staleMoveStay
	}
	// M-958: a cache-preserving wait pins the task to its warm member. Do
	// not re-resolve it onto a cold tier while the cache is still valid and
	// the member remains healthy; the claim fence takes it as soon as a
	// slot opens.
	if task.IsWarmResume && task.WarmWaitUntil.Valid && time.Now().Before(task.WarmWaitUntil.Time) &&
		s.warmStampHealthy(ctx, agent, task) {
		return task, staleMoveStay
	}
	// A stamp that still has a free slot stays: the task is claimable where
	// it sits and hopping runtimes would only race the claim.
	if s.staleStampHasCapacity(ctx, agent, task) {
		return task, staleMoveStay
	}
	res, sameTier, ok := s.reResolveStampedTierTask(ctx, agent, task)
	if !ok {
		return task, staleMoveNoCapacity
	}
	if sameTier {
		// M-955: the stamp stays, but the warm flags must follow the fresh
		// resolution — an expired wait or a newly matched live session would
		// otherwise keep the stale claim-fence behavior.
		return s.refreshStaleStampWarm(ctx, task, res), staleMoveStay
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
		// M-955: carry the fresh resolution's warm flags instead of clearing
		// them, so a move onto another member that holds a live session keeps
		// its resume burst and warm wait.
		IsWarmResume:  res.isWarmResume,
		WarmWaitUntil: res.warmWaitUntil,
		OldRuntimeID:  task.RuntimeID,
	})
	if merr != nil {
		if errors.Is(merr, pgx.ErrNoRows) {
			// A concurrent claim or restamp won the row; it is no longer
			// a queued stamped row, so there is nothing to move.
			return task, staleMoveStay
		}
		slog.Warn("stale tier move failed: task stays queued",
			"task_id", util.UUIDToString(task.ID), "error", merr)
		return task, staleMoveStay
	}
	// M-958: a moved row is the new identity for this (issue, role).
	s.stampTierBinding(ctx, moved, TierTriggerOverride{})
	return moved, staleMoveMoved
}

// refreshStaleStampWarm rewrites is_warm_resume / warm_wait_until on a stale
// row whose re-resolve landed back on the same tier+member (M-955). It is a
// no-op write when the flags already match, and returns the row as stored.
func (s *TaskService) refreshStaleStampWarm(ctx context.Context, task db.AgentTaskQueue, res tierResolution) db.AgentTaskQueue {
	if task.IsWarmResume == res.isWarmResume && warmWaitEqual(task.WarmWaitUntil, res.warmWaitUntil) {
		return task
	}
	row, err := s.Queries.RefreshQueuedTierTaskWarm(ctx, db.RefreshQueuedTierTaskWarmParams{
		ID:            task.ID,
		RuntimeID:     task.RuntimeID,
		IsWarmResume:  res.isWarmResume,
		WarmWaitUntil: res.warmWaitUntil,
	})
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("stale tier move: warm flag refresh failed",
				"task_id", util.UUIDToString(task.ID), "error", err)
		}
		return task
	}
	return row
}

func warmWaitEqual(a, b pgtype.Timestamptz) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.Time.Equal(b.Time)
}

// staleStampHasCapacity reports whether the task's stamped slot can take it
// right now, using the same health + capacity gates the resolver and the
// claim fence use (member/tier quota vs host cap). Unknown rows fail closed
// as "no capacity" so a row we cannot evaluate becomes a move candidate
// rather than stuck. A stamp on a disabled, cooled, or unclaimable
// runtime/member is NOT capacity even when free > 0 (M-897 review).
func (s *TaskService) staleStampHasCapacity(ctx context.Context, agent db.Agent, task db.AgentTaskQueue) bool {
	now := time.Now()
	if task.TierMemberID.Valid {
		member, err := s.Queries.GetModelTierMember(ctx, task.TierMemberID)
		if err != nil || !member.RuntimeID.Valid {
			return false
		}
		if !member.Enabled || tierCoolingDown(member.CooldownUntil, now) {
			return false
		}
		rt, rerr := s.Queries.GetAgentRuntime(ctx, member.RuntimeID)
		if rerr != nil || !isRuntimeClaimable(rt) || s.daemonFull(ctx, rt, task.ID) {
			return false
		}
		// M-958: a warm row may use the member's resume_concurrency burst,
		// exactly as the claim fence does. M-1009: exclude the row itself
		// from the committed counts — it is queued, so without the
		// exclusion it counts against its own stamp and an idle
		// provider_slots=1 member falsely reads as having no capacity.
		free, ferr := MemberFreeSlotsForKindExcluding(ctx, s.FeatureFlags, s.Queries, member, rt, warmBurstActive(task, now), task.ID)
		return ferr == nil && free > 0
	}
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID:          task.TierID,
		WorkspaceID: agent.WorkspaceID,
	})
	if err != nil || !tier.RuntimeID.Valid {
		return false
	}
	if !tier.Enabled || tierCoolingDown(tier.CooldownUntil, now) {
		return false
	}
	rt, rerr := s.Queries.GetAgentRuntime(ctx, tier.RuntimeID)
	if rerr != nil || !isRuntimeClaimable(rt) || s.daemonFull(ctx, rt, task.ID) {
		return false
	}
	// M-1009: same self-exclusion as the member path above.
	free, ferr := LegacyTierFreeSlotsExcluding(ctx, s.FeatureFlags, s.Queries, tier, rt, task.ID)
	return ferr == nil && free > 0
}

// warmStampHealthy reports whether the member a warm task is pinned to is
// still enabled, not cooling and on a claimable runtime. It deliberately
// ignores capacity: a full warm member is still healthy and the task waits
// for its slot (or its cache deadline), while an unhealthy member releases
// the pin immediately.
func (s *TaskService) warmStampHealthy(ctx context.Context, agent db.Agent, task db.AgentTaskQueue) bool {
	now := time.Now()
	if task.TierMemberID.Valid {
		member, err := s.Queries.GetModelTierMember(ctx, task.TierMemberID)
		if err != nil || !member.RuntimeID.Valid || !member.Enabled || tierCoolingDown(member.CooldownUntil, now) {
			return false
		}
		rt, err := s.Queries.GetAgentRuntime(ctx, member.RuntimeID)
		return err == nil && isRuntimeClaimable(rt)
	}
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID: task.TierID, WorkspaceID: agent.WorkspaceID,
	})
	if err != nil || !tier.RuntimeID.Valid || !tier.Enabled || tierCoolingDown(tier.CooldownUntil, now) {
		return false
	}
	rt, err := s.Queries.GetAgentRuntime(ctx, tier.RuntimeID)
	return err == nil && isRuntimeClaimable(rt)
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
		// M-935: a stale failover replacement never affinity-sticks back.
		// M-1079: and never re-resolves onto a member an earlier hop failed on.
		if isFailoverReplacementTask(task) {
			override.SkipWarmAffinity = true
			applyFailoverHistoryExclusions(&override, task)
		}
		override.FreshSession = taskStartsFreshSession(task)
		// M-1066 B4: an expired warm wait must not re-pin to a busy member.
		if task.IsWarmResume && task.WarmWaitUntil.Valid && !time.Now().Before(task.WarmWaitUntil.Time) {
			override.DisallowWarmWait = true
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
	staleOverride := TierTriggerOverride{
		ThreadCommentID: task.TriggerCommentID,
		FreshSession:    taskStartsFreshSession(task),
	}
	if isFailoverReplacementTask(task) {
		staleOverride.SkipWarmAffinity = true
		applyFailoverHistoryExclusions(&staleOverride, task)
	}
	// M-1066 B4: an expired warm wait must not re-pin to a busy member.
	if task.IsWarmResume && task.WarmWaitUntil.Valid && !time.Now().Before(task.WarmWaitUntil.Time) {
		staleOverride.DisallowWarmWait = true
	}
	res, err := s.resolveAgentTierForIssueWithOverride(ctx, agent, task.IssueID, issueProps, staleOverride)
	if err != nil {
		return none, false, false
	}
	return res, sameTier(res), true
}
