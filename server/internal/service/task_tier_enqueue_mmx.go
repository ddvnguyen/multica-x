package service

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Fork-only tier-enqueue, rapid-duplicate coalescing, and restamp sweep helpers
// extracted from task.go (Tier 3 seam). Behavior and lock order (MUL-9501) are
// unchanged.

// ErrExplicitTierUnavailable means an M-359 explicit pick (`@agent#tier` or
// tier picker) named a tier that does not exist, is disabled, or is not
// selected for a use_tiers agent. Callers block the trigger with
// tier_unavailable: no fallback, no queue. Wrap errUnknownTier so errors.Is
// works through either layer.
var ErrExplicitTierUnavailable = errUnknownTier

// ErrTierPickRequiresRole means an explicit tier pick targeted a plain Agent.
// Agent-Roles pick tiers by role; plain Agents pick a runtime and model. The
// write boundary refuses the pick with 400 instead of silently running it.
var ErrTierPickRequiresRole = errors.New("tier picks are only available for Agent-Roles")

func (s *TaskService) broadcastQueuedOnly(ctx context.Context, task db.AgentTaskQueue) {
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, task)
}

// EnqueueDeferredChannelIssueTaskByActor is the create-with-assignee variant of
// EnqueueDeferredChannelIssueTask. actorUserID is the member who created the
// issue with the assignee, and becomes the accountable human for the run
// (M-752 R1): without it the run fell back to the issue creator and was
// relabelled creator_fallback, so a person's own create no longer looked like
// their own action.
func (s *TaskService) EnqueueDeferredChannelIssueTaskByActor(ctx context.Context, issue db.Issue, fireAt time.Time, actorUserID pgtype.UUID) (db.AgentTaskQueue, error) {
	task, err := s.enqueueIssueTask(ctx, issue, pgtype.UUID{}, false, "", actorUserID, pgtype.UUID{}, pgtype.Timestamptz{Time: fireAt, Valid: true}, OriginDerived)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	// The task is durable but not claimable yet. Wake once without a task ID so
	// the daemon refreshes its deferred schedule without treating it as ready.
	s.notifyRuntimeMayHaveWork(task.RuntimeID, "")
	return task, nil
}

// createDeferredChannelIssueTaskWithActor is the create-with-assignee variant
// that runs inside the issue's transaction (M-752 R1).
func (s *TaskService) createDeferredChannelIssueTaskWithActor(ctx context.Context, q *db.Queries, issue db.Issue, fireAt time.Time, actorUserID pgtype.UUID) (db.AgentTaskQueue, error) {
	txService := &TaskService{Queries: q}
	return txService.enqueueIssueTask(ctx, issue, pgtype.UUID{}, false, "", actorUserID, pgtype.UUID{}, pgtype.Timestamptz{Time: fireAt, Valid: true}, OriginDerived)
}

// EnqueueTaskForIssueWithTierHandoff is the M-359 explicit-pick variant of
// EnqueueTaskForIssueWithHandoff: override carries the tier-picker (or
// runtime+model) selection for the assign-triggered run.
func (s *TaskService) EnqueueTaskForIssueWithTierHandoff(ctx context.Context, issue db.Issue, handoffNote string, actorUserID pgtype.UUID, wasCorrected bool, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	if actorUserID.Valid && issue.AssigneeID.Valid {
		s.ClearCardTierFailuresForAgent(ctx, issue, issue.AssigneeID)
	}
	return s.enqueueIssueTaskWithOverride(ctx, issue, pgtype.UUID{}, false, handoffNote, actorUserID, pgtype.UUID{}, pgtype.Timestamptz{}, OriginDerived, wasCorrected, override)
}

// EnqueueTaskForIssueWithHandoffAndCorrection is the back-step variant of
// EnqueueTaskForIssueWithHandoff (M-604): wasCorrected stamps the task's
// context so the claim renders the mmx inner-loop line.
func (s *TaskService) EnqueueTaskForIssueWithHandoffAndCorrection(ctx context.Context, issue db.Issue, handoffNote string, actorUserID pgtype.UUID, wasCorrected bool) (db.AgentTaskQueue, error) {
	return s.enqueueIssueTaskWithCommentPlanAndOverride(ctx, issue, pgtype.UUID{}, nil, false, handoffNote, actorUserID, pgtype.UUID{}, pgtype.Timestamptz{}, OriginDerived, false, wasCorrected, TierTriggerOverride{}, nil, false, nil)
}

// EnqueueTaskForSquadLeaderWithHandoffAndCorrection is the back-step variant
// of EnqueueTaskForSquadLeaderWithHandoff (M-604).
func (s *TaskService) EnqueueTaskForSquadLeaderWithHandoffAndCorrection(ctx context.Context, issue db.Issue, leaderID pgtype.UUID, squadID pgtype.UUID, handoffNote string, actorUserID pgtype.UUID, wasCorrected bool) (db.AgentTaskQueue, error) {
	return s.enqueueMentionTaskWithCommentPlanAndOverride(ctx, issue, leaderID, pgtype.UUID{}, nil, true, squadID, false, handoffNote, actorUserID, pgtype.UUID{}, OriginDerived, false, false, wasCorrected, TierTriggerOverride{}, nil)
}

func (s *TaskService) enqueueIssueTaskWithOverride(ctx context.Context, issue db.Issue, triggerCommentID pgtype.UUID, forceFreshSession bool, handoffNote string, actorUserID pgtype.UUID, rerunOfTaskID pgtype.UUID, fireAt pgtype.Timestamptz, origin RunOrigin, wasCorrected bool, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	return s.enqueueIssueTaskWithCommentPlanAndOverride(ctx, issue, triggerCommentID, nil, forceFreshSession, handoffNote, actorUserID, rerunOfTaskID, fireAt, origin, false, wasCorrected, override, nil, false, nil)
}

// EnqueueTaskForMentionWithTier is the M-359 explicit-pick variant of
// EnqueueTaskForMention: override carries the `@agent#tier` (or picker)
// selection. Unknown tier → typed error (blocked); full tier → parked row,
// queued (never a fallback).
func (s *TaskService) EnqueueTaskForMentionWithTier(ctx context.Context, issue db.Issue, agentID pgtype.UUID, triggerCommentID pgtype.UUID, origin RunOrigin, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	return s.enqueueMentionTaskWithOverride(ctx, issue, agentID, triggerCommentID, false, pgtype.UUID{}, false, "", pgtype.UUID{}, pgtype.UUID{}, origin, override)
}

func (s *TaskService) enqueueMentionTaskWithOverride(ctx context.Context, issue db.Issue, agentID pgtype.UUID, triggerCommentID pgtype.UUID, isLeader bool, squadID pgtype.UUID, forceFreshSession bool, handoffNote string, actorUserID pgtype.UUID, rerunOfTaskID pgtype.UUID, origin RunOrigin, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	return s.enqueueMentionTaskWithCommentPlanAndOverride(ctx, issue, agentID, triggerCommentID, nil, isLeader, squadID, forceFreshSession, handoffNote, actorUserID, rerunOfTaskID, origin, false, false, false, override, nil)
}

// EnqueueTaskForSquadLeaderWithTier preserves the leader role while applying
// an explicit tier selected on an @agent mention (M-359).
func (s *TaskService) EnqueueTaskForSquadLeaderWithTier(ctx context.Context, issue db.Issue, leaderID pgtype.UUID, squadID pgtype.UUID, triggerCommentID pgtype.UUID, origin RunOrigin, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	return s.enqueueMentionTaskWithOverride(ctx, issue, leaderID, triggerCommentID, true, squadID, false, "", pgtype.UUID{}, pgtype.UUID{}, origin, override)
}

// EnqueueQuickCreateTaskWithTier is the M-359 explicit-pick variant of
// EnqueueQuickCreateTask.
func (s *TaskService) EnqueueQuickCreateTaskWithTier(ctx context.Context, workspaceID, requesterID pgtype.UUID, agentID, squadID pgtype.UUID, prompt, priority, dueDate string, projectID, parentIssueID pgtype.UUID, attachmentIDs []pgtype.UUID, override TierTriggerOverride) (db.AgentTaskQueue, error) {
	return s.enqueueQuickCreateTaskWithOverride(ctx, workspaceID, requesterID, agentID, squadID, prompt, priority, dueDate, projectID, parentIssueID, attachmentIDs, nil, override)
}

// SendDirectChatMessageWithTier is the M-359 explicit-pick variant of
// SendDirectChatMessage.
func (s *TaskService) SendDirectChatMessageWithTier(
	ctx context.Context,
	session db.ChatSession,
	agent db.Agent,
	initiatorUserID pgtype.UUID,
	content string,
	attachmentIDs []pgtype.UUID,
	uploaderType string,
	uploaderID pgtype.UUID,
	override TierTriggerOverride,
	mode ChatSendMode,
) (*DirectChatSendResult, error) {
	return s.sendDirectChatMessageWithOverride(ctx, session, agent, initiatorUserID, content, attachmentIDs, uploaderType, uploaderID, nil, override, mode)
}

// coalesceRapidDuplicateIssueEnqueue implements M-989 rapid-duplicate
// coalescing at task enqueue: a trigger for the same (issue, agent) arriving
// while a run created inside the 120s window is still queued/dispatched/running
// must not start a second concurrent run. A human comment trigger is folded
// into the active run as a planned follow-up instead of being dropped; other
// duplicate triggers coalesce. Reruns, failovers, deferred tasks, answer/verdict
// resumes and corrections keep their own lifecycle and are excluded.
func (s *TaskService) coalesceRapidDuplicateIssueEnqueue(
	ctx context.Context,
	issue db.Issue,
	agent db.Agent,
	triggerCommentID pgtype.UUID,
	rerunOfTaskID pgtype.UUID,
	freshRerun bool,
	fireAt pgtype.Timestamptz,
	attr attribution.Result,
	override TierTriggerOverride,
) bool {
	evidenceKind := string(attr.EvidenceKind)
	dedupExempt := override.SkipEnqueueDedup ||
		evidenceKind == EvidencePlanVerdict || evidenceKind == EvidenceQuestionAnswer
	if rerunOfTaskID.Valid || freshRerun || fireAt.Valid || dedupExempt || evidenceKind == "" {
		return false
	}
	recent, recentErr := s.Queries.FindRecentActiveTaskForIssueAndAgent(ctx, db.FindRecentActiveTaskForIssueAndAgentParams{
		IssueID: issue.ID,
		AgentID: agent.ID,
		Since:   pgtype.Timestamptz{Time: time.Now().Add(-wakeupDuplicateWindow), Valid: true},
	})
	// Only a duplicate of the same trigger kind coalesces (M-989): a human
	// comment, workflow handoff or next-step run beside a different active run
	// keeps its own queued successor.
	if recentErr != nil || !recent.TriggerEvidenceKind.Valid || recent.TriggerEvidenceKind.String != evidenceKind {
		return false
	}
	if triggerCommentID.Valid {
		if _, mergeErr := s.Queries.RegisterPlannedCommentForActiveTask(ctx, db.RegisterPlannedCommentForActiveTaskParams{
			CommentID: triggerCommentID,
			IssueID:   issue.ID,
			AgentID:   agent.ID,
			TierID:    tierSlotID(override.TierID, pgtype.Bool{Bool: override.TierID.Valid, Valid: true}),
			HeadSha:   headShaText(s.ResolveIssueReviewSHA(ctx, issue.ID)),
		}); mergeErr == nil {
			slog.Info("task enqueue coalesced into active run with planned comment",
				"issue_id", util.UUIDToString(issue.ID),
				"agent_id", util.UUIDToString(agent.ID),
				"active_task_id", util.UUIDToString(recent.ID),
				"task_status", recent.Status,
			)
			return true
		}
		// No compatible active task absorbed the comment: never drop a human
		// comment, fall through to the ordinary enqueue.
		return false
	}
	slog.Info("task enqueue coalesced into recent active run",
		"issue_id", util.UUIDToString(issue.ID),
		"agent_id", util.UUIDToString(agent.ID),
		"active_task_id", util.UUIDToString(recent.ID),
		"task_status", recent.Status,
	)
	return true
}

// restampQueuedTierTask re-resolves a runtime-less queued row (M-351: enqueue
// found no tier with capacity) and stamps it when a slot frees. Returns false
// when tiers are still full or the agent left use_tiers — the row stays
// queued and a later capacity change retries. Tier selection errors fail
// loudly: unlike full tiers they are not backpressure.
// M-423: explicit rows re-resolve with the task's stored originator as the
// trusted requester — the stamp was owner-authorized at enqueue, and
// membership/tier protection is re-checked here (changed membership or a
// newly manual-only tier keeps the row queued, never silently downgraded to
// auto-resolve). Auto rows re-resolve with their issue's context so the
// difficulty floor applies on restamp too.
func (s *TaskService) restampQueuedTierTask(ctx context.Context, task db.AgentTaskQueue) (db.AgentTaskQueue, bool) {
	agent, err := s.Queries.GetAgent(ctx, task.AgentID)
	if err != nil {
		return task, false
	}
	// M-499 slice 2: a parked Role row re-authorizes the Role and revalidates a
	// forced pick on every retry (deletion, archive, permission change or a tier
	// leaving the Role's list all keep it queued). The forced tier is recovered
	// from the existing tier_id + tier_explicit stamp; auto rows keep resolving
	// from the role-keyed list. Only runtime-less parked rows reach here.
	if roleRunEnabled(ctx, s, agent) {
		override := queuedTierOverride(task)
		override.Requester = task.OriginatorUserID
		if task.TierExplicit && task.TierID.Valid {
			override.TierID = task.TierID
		} else {
			// M-662: a parked auto row re-resolves with the same soft thread
			// preference it had at enqueue, so the tier is not lost on retry.
			// Gate a manual-only tier on the comment's actual member author,
			// never on an inherited originator of an agent-authored comment.
			override.ThreadCommentID = task.TriggerCommentID
			if comment, cerr := s.Queries.GetComment(ctx, task.TriggerCommentID); cerr == nil && comment.AuthorType == "member" {
				override.ThreadAuthorID = comment.AuthorID
			}
			// M-935: a parked failover replacement never affinity-sticks back.
			// M-1079: and never re-resolves onto a member an earlier hop failed on.
			if isFailoverReplacementTask(task) {
				override.SkipWarmAffinity = true
				applyFailoverHistoryExclusions(&override, task)
			}
		}
		var issueProps []byte
		if task.IssueID.Valid {
			if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
				issueProps = issue.Properties
			}
		}
		res, _, queuedOnly, rerr := s.applyRoleTierResolutionForConversation(ctx, agent, agent.WorkspaceID, conversationScope(task.IssueID, override), issueProps, override)
		if rerr != nil || queuedOnly {
			// M-838: a Role row parked past the bounded window leaves its
			// role list for an allow_fallback tier, or fails as tier_exhausted.
			if queuedOnly {
				return s.parkOverrun(ctx, task, agent)
			}
			return task, false
		}
		stamped, serr := s.Queries.RestampQueuedTierTask(ctx, db.RestampQueuedTierTaskParams{
			ID:                    task.ID,
			RuntimeID:             res.runtimeID,
			ModelOverride:         res.modelOverride,
			ThinkingLevelOverride: res.thinkingLevel,
			ServiceTierOverride:   res.serviceTier,
			TierID:                res.tierID,
			TierMemberID:          res.memberID,
			TierQualityFallback:   res.qualityFallback,
			TierQualityUnverified: res.qualityUnverified,
			IsWarmResume:          res.isWarmResume,
			WarmWaitUntil:         res.warmWaitUntil,
		})
		if serr != nil {
			slog.Warn("role tier restamp write failed: task stays queued",
				"task_id", util.UUIDToString(task.ID), "error", serr)
			return task, false
		}
		// A parked failover replacement must keep SkipWarmAffinity so a
		// healthy prior binding cannot swallow its rebind.
		s.stampTierBinding(ctx, stamped, override)
		return stamped, true
	}
	// M-359: an explicit-pick row waits on ITS tier only — never the
	// idx-ranked fallback. A use_tiers=false agent with a parked explicit
	// row keeps it too (plain rows never park).
	var res tierResolution
	failover := isFailoverReplacementTask(task)
	var presetRequest struct {
		PresetID string `json:"requested_preset_id"`
		TierID   string `json:"requested_tier_id"`
	}
	if len(task.Context) > 0 {
		_ = json.Unmarshal(task.Context, &presetRequest)
	}
	if presetRequest.PresetID != "" && presetRequest.TierID != "" {
		presetID, perr := util.ParseUUID(presetRequest.PresetID)
		tierID, terr := util.ParseUUID(presetRequest.TierID)
		if perr != nil || terr != nil {
			return task, false
		}
		var issueProps []byte
		if task.IssueID.Valid {
			if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
				issueProps = issue.Properties
			}
		}
		var queuedOnly bool
		res, _, queuedOnly, err = s.applyTierResolutionWithOverride(ctx, agent, task.IssueID, issueProps, TierTriggerOverride{
			TierID: tierID, PresetID: presetID, PresetAgentID: agent.ID, Requester: task.OriginatorUserID,
			FreshSession: taskStartsFreshSession(task),
		}, task.OriginatorUserID)
		if queuedOnly {
			return task, false
		}
	} else if task.TierExplicit && task.TierID.Valid {
		res, err = s.resolveExplicitTierByIDAs(ctx, agent, task.TierID, task.OriginatorUserID, task.IssueID, task.TriggerCommentID, failover || taskStartsFreshSession(task))
	} else {
		if !agent.UseTiers {
			return task, false
		}
		var issueProps []byte
		var issueID pgtype.UUID
		if task.IssueID.Valid {
			issueID = task.IssueID
			if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
				issueProps = issue.Properties
			}
		}
		restampOverride := queuedTierOverride(task)
		restampOverride.ThreadCommentID = task.TriggerCommentID
		if failover {
			restampOverride.SkipWarmAffinity = true
			// M-1079: rebuild the chain exclusions from the task's history.
			applyFailoverHistoryExclusions(&restampOverride, task)
		}
		res, err = s.resolveAgentTierForConversation(ctx, agent, conversationScope(issueID, restampOverride), issueProps, restampOverride)
	}
	if err != nil {
		if errors.Is(err, errNoTierCapacity) || errors.Is(err, errNoExplicitTierCapacity) || errors.Is(err, errUnknownTier) {
			// M-838: only a plain auto row takes the bounded-park path; an
			// explicit tier/preset pick keeps waiting for its own tier.
			if errors.Is(err, errNoTierCapacity) {
				return s.parkOverrun(ctx, task, agent)
			}
			return task, false
		}
		slog.Warn("tier restamp failed: task stays queued",
			"task_id", util.UUIDToString(task.ID), "error", err)
		return task, false
	}
	stamped, serr := s.Queries.RestampQueuedTierTask(ctx, db.RestampQueuedTierTaskParams{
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
		IsWarmResume:          res.isWarmResume,
		WarmWaitUntil:         res.warmWaitUntil,
	})
	if serr != nil {
		slog.Warn("tier restamp write failed: task stays queued",
			"task_id", util.UUIDToString(task.ID), "error", serr)
		return task, false
	}
	s.stampTierBinding(ctx, stamped, TierTriggerOverride{SkipWarmAffinity: failover})
	return stamped, true
}

// RestampRuntimelessTierTasks is the M-351 capacity-freed sweep: every
// runtime-less queued row a tier enqueue left behind (no tier had capacity)
// gets one re-resolve per pass, oldest first, one per agent. Stamped rows are
// broadcast + daemon-woken like any fresh enqueue; still-full rows stay
// queued for the next trigger. Returns the stamped rows for tests.
func (s *TaskService) RestampRuntimelessTierTasks(ctx context.Context) []db.AgentTaskQueue {
	pending, err := s.Queries.ListRuntimelessTierTasks(ctx)
	if err != nil {
		slog.Warn("tier restamp sweep: list failed", "error", err)
		return nil
	}
	var stamped []db.AgentTaskQueue
	for _, task := range pending {
		row, ok := s.restampQueuedTierTask(ctx, task)
		if !ok {
			continue
		}
		stamped = append(stamped, row)
		slog.Info("tier restamp sweep: task stamped",
			"task_id", util.UUIDToString(row.ID),
			"runtime_id", util.UUIDToString(row.RuntimeID),
			"agent_id", util.UUIDToString(row.AgentID),
		)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, row)
		s.NotifyTaskEnqueued(ctx, row)
	}
	return stamped
}

// RestampRuntimelessTierTasksForWorkspace is the workspace-scoped sweep,
// run on offline->online flips. Shares the per-row path with the global
// sweep so both triggers stamp identically.
func (s *TaskService) RestampRuntimelessTierTasksForWorkspace(ctx context.Context, workspaceID string) []db.AgentTaskQueue {
	wsUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		return nil
	}
	pending, qerr := s.Queries.ListRuntimelessTierTasksForWorkspace(ctx, wsUUID)
	if qerr != nil {
		slog.Warn("tier restamp sweep: workspace list failed", "error", qerr)
		return nil
	}
	var stamped []db.AgentTaskQueue
	for _, task := range pending {
		row, ok := s.restampQueuedTierTask(ctx, task)
		if !ok {
			continue
		}
		stamped = append(stamped, row)
		s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, row)
		s.NotifyTaskEnqueued(ctx, row)
	}
	return stamped
}

// NotifyTaskFinishedAndRestampTiers is NotifyTaskFinished plus the M-351
// capacity-freed trigger: a task reaching a terminal state frees a provider
// slot, which may unblock a runtime-less queued tier task (or let an M-897
// stale stamped row move onto the freed tier). Terminal paths
// with a ctx call this; the sweeps are best-effort after commit.
func (s *TaskService) NotifyTaskFinishedAndRestampTiers(ctx context.Context, task db.AgentTaskQueue) {
	s.NotifyTaskFinished(task)
	s.RestampRuntimelessTierTasks(ctx)
	s.RestampStaleStampedTierTasks(ctx)
}

// notifyTasksFinishedAndRestampTiers is the batch form plus the M-351
// capacity-freed trigger: terminal transitions may free provider slots
// (M-897: also a stale stamped row's chance to move).
func (s *TaskService) notifyTasksFinishedAndRestampTiers(ctx context.Context, tasks []db.AgentTaskQueue) {
	s.notifyTasksFinished(tasks)
	if len(tasks) > 0 {
		s.RestampRuntimelessTierTasks(ctx)
		s.RestampStaleStampedTierTasks(ctx)
	}
}
