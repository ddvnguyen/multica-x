package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/redact"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// Fork-only claim, completion, failure, cooldown, failover, and correction
// helpers extracted from task.go (Tier 3 seam). Behavior and lock order
// (MUL-9501) are unchanged.

// taskTranscriptIsSessionOwned reports whether the task's transcript lives in
// an external session store rather than in task_message rows (M-102): a dsh
// runtime whose session pointer the daemon pinned mid-run. One runtime lookup
// on a rare path (task cancellation finalization).
func taskTranscriptIsSessionOwned(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue) bool {
	if !task.RuntimeID.Valid || !task.SessionID.Valid || strings.TrimSpace(task.SessionID.String) == "" {
		return false
	}
	rt, err := qtx.GetAgentRuntime(ctx, task.RuntimeID)
	if err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(rt.Provider), "dsh")
}

// enforceClaimTierCapacityInTx implements the M-887/M-1009 per-member (or
// legacy tier) provider_slots backstop inside the claim transaction. Returns
// requeued=true (with outcome set to "tier_no_capacity") when the claimed row
// exceeded capacity and was requeued; returns a non-nil error (with outcome set)
// on DB failure.
func enforceClaimTierCapacityInTx(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue) (requeued bool, outcome string, err error) {
	if task.TierMemberID.Valid {
		over, overErr := qtx.TierMemberTaskOverCapacity(ctx, task.ID)
		if overErr != nil {
			return false, "error_tier_capacity", fmt.Errorf("check member capacity: %w", overErr)
		}
		if over {
			if _, rqErr := qtx.RequeueAgentTaskAfterClaimFailure(ctx, db.RequeueAgentTaskAfterClaimFailureParams{
				TaskID:       task.ID,
				RuntimeID:    task.RuntimeID,
				DispatchedAt: task.DispatchedAt,
			}); rqErr != nil {
				return false, "error_tier_requeue", fmt.Errorf("requeue over-capacity member task: %w", rqErr)
			}
			return true, "tier_no_capacity", nil
		}
	} else if task.TierID.Valid {
		over, overErr := qtx.TierTaskOverCapacity(ctx, task.ID)
		if overErr != nil {
			return false, "error_tier_capacity", fmt.Errorf("check tier capacity: %w", overErr)
		}
		if over {
			if _, rqErr := qtx.RequeueAgentTaskAfterClaimFailure(ctx, db.RequeueAgentTaskAfterClaimFailureParams{
				TaskID:       task.ID,
				RuntimeID:    task.RuntimeID,
				DispatchedAt: task.DispatchedAt,
			}); rqErr != nil {
				return false, "error_tier_requeue", fmt.Errorf("requeue over-capacity tier task: %w", rqErr)
			}
			return true, "tier_no_capacity", nil
		}
	}
	// M-1331: claim-time single-slot hour_quota collision guard keyed on the
	// runtime across ALL agents, tiers, and untiered claims bound to
	// task.RuntimeID. Runs under the caller's LockRuntimeClaimCapacity advisory
	// lock after ClaimAgentTask has already moved this row to 'dispatched', so
	// active > 1 means another task already occupies the shared 1-slot runtime
	// (e.g. Freebuff 0ca44a4e).
	if task.RuntimeID.Valid {
		active, aErr := qtx.CountActiveTasksByRuntime(ctx, task.RuntimeID)
		if aErr != nil {
			return false, "error_tier_capacity", fmt.Errorf("check hour_quota runtime occupancy: %w", aErr)
		}
		if active > 1 {
			singleSlot, sErr := runtimeBoundToSingleSlotHourQuota(ctx, qtx, task.RuntimeID)
			if sErr != nil {
				return false, "error_tier_capacity", fmt.Errorf("check hour_quota runtime binding: %w", sErr)
			}
			if singleSlot {
				if _, rqErr := qtx.RequeueAgentTaskAfterClaimFailure(ctx, db.RequeueAgentTaskAfterClaimFailureParams{
					TaskID:       task.ID,
					RuntimeID:    task.RuntimeID,
					DispatchedAt: task.DispatchedAt,
				}); rqErr != nil {
					return false, "error_tier_requeue", fmt.Errorf("requeue collided hour_quota task: %w", rqErr)
				}
				return true, "tier_no_capacity", nil
			}
		}
	}
	return false, "", nil
}

// runtimeBoundToSingleSlotHourQuota reports whether runtimeID is referenced by
// any enabled single-slot hour_quota tier member (or legacy memberless tier)
// in the runtime's workspace (M-1331). Checking by runtime prevents untiered
// claims from bypassing the guard while a tiered task occupies the shared slot,
// and vice versa.
func runtimeBoundToSingleSlotHourQuota(ctx context.Context, qtx *db.Queries, runtimeID pgtype.UUID) (bool, error) {
	rt, err := qtx.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	tiers, err := qtx.ListModelTiers(ctx, rt.WorkspaceID)
	if err != nil {
		return false, err
	}
	for _, t := range tiers {
		if !t.Enabled || CostModelFromTier(t.CostModel) != CostModelHourQuota {
			continue
		}
		members, mErr := qtx.ListModelTierMembers(ctx, t.ID)
		if mErr != nil {
			return false, mErr
		}
		if len(members) > 0 {
			for _, m := range members {
				if m.Enabled && m.RuntimeID == runtimeID && isSingleSlotHourQuota(t.CostModel, m.ProviderSlots) {
					return true, nil
				}
			}
			continue
		}
		if t.RuntimeID == runtimeID && isSingleSlotHourQuota(t.CostModel, t.ProviderSlots) {
			return true, nil
		}
	}
	return false, nil
}

// recordTierCompletionInTx resets consecutive idle/quota strikes (M-887/M-914)
// and touches the hour_quota lease ledger (M-959) inside the completion tx.
func recordTierCompletionInTx(ctx context.Context, qtx *db.Queries, t db.AgentTaskQueue, sessionID string) error {
	if t.TierMemberID.Valid {
		if err := qtx.ResetModelTierMemberIdleStrikes(ctx, t.TierMemberID); err != nil {
			return fmt.Errorf("reset member idle strikes: %w", err)
		}
		if err := qtx.ResetModelTierMemberQuotaStrikes(ctx, t.TierMemberID); err != nil {
			return fmt.Errorf("reset member quota strikes: %w", err)
		}
	}
	_ = touchHourQuotaLease(ctx, qtx, t, sessionID)
	// M-1292: a success on a tier clears the agent's card-level failure counts.
	clearCardTierFailuresInTx(ctx, qtx, t)
	return nil
}

// FailTaskWithReport is the FailTaskWithTransition entry point for a daemon's
// terminal report. It carries the positive NoToolCallsStarted evidence the
// auto-retry guard needs: when the turn cannot be certified tool-free, a Trae
// prompt-stream disconnect stays non-retryable because restoring the session
// replays history and the next prompt can execute the same tool again.
func (s *TaskService) FailTaskWithReport(ctx context.Context, taskID pgtype.UUID, report protocol.TaskFailRequest) (*db.AgentTaskQueue, bool, error) {
	return s.failTaskWithTransition(ctx, taskID, report, nil)
}

// recordTierFailureInTx updates the hour_quota lease ledger (M-959/M-1015) and
// arms member/tier cooldowns (M-481/M-695/M-887/M-914/M-918/M-1079) inside the
// failure transaction. Returns cooled=true when a cooldown was armed so the
// caller can broadcast after commit.
func recordTierFailureInTx(
	ctx context.Context,
	qtx *db.Queries,
	t db.AgentTaskQueue,
	sessionID string,
	failureReason string,
	errMsg string,
	preSessionFailure bool,
	wantRetry bool,
	noToolCallsStarted bool,
	outputBytes int64,
	idleWatchdogWasted bool,
) (cooled bool, policyRetryPending bool, zeroOutput bool, err error) {
	if preSessionFailure {
		_ = rollbackHourQuotaLeaseForTask(ctx, qtx, t)
	} else {
		_ = touchHourQuotaLease(ctx, qtx, t, sessionID)
	}

	policyRetryPending = failureReason == taskfailure.ReasonPromptPolicyRefused.String() && wantRetry
	zeroOutput = noToolCallsStarted && outputBytes <= 0
	if (tierCooldownReasons[failureReason] || selectionRefusalCooldown(failureReason, zeroOutput)) && !policyRetryPending {
		if err := armTierCooldownInTx(ctx, qtx, t, failureReason, errMsg, zeroOutput); err != nil {
			return false, policyRetryPending, zeroOutput, err
		}
		return true, policyRetryPending, zeroOutput, nil
	}
	if idleWatchdogWasted {
		localTier, lerr := isLocalTierInTx(ctx, qtx, t.TierID)
		if lerr != nil {
			return false, policyRetryPending, zeroOutput, lerr
		}
		if !localTier {
			window := tierIdleWatchdogCooldown(1)
			if t.TierMemberID.Valid {
				strikes, err := qtx.IncrementModelTierMemberIdleStrikes(ctx, t.TierMemberID)
				if err != nil {
					return false, policyRetryPending, zeroOutput, fmt.Errorf("count idle watchdog strike: %w", err)
				}
				window = tierIdleWatchdogCooldown(strikes)
				until := pgtype.Timestamptz{Time: time.Now().Add(window), Valid: true}
				if err := qtx.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
					ID:            t.TierMemberID,
					CooldownUntil: until,
				}); err != nil {
					return false, policyRetryPending, zeroOutput, fmt.Errorf("arm member cooldown: %w", err)
				}
				if err := propagateTierMemberCooldown(ctx, qtx, t.TierMemberID, until); err != nil {
					return false, policyRetryPending, zeroOutput, err
				}
			} else if t.TierID.Valid {
				if err := qtx.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
					ID:            t.TierID,
					CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(window), Valid: true},
				}); err != nil {
					return false, policyRetryPending, zeroOutput, fmt.Errorf("arm tier cooldown: %w", err)
				}
			} else {
				// Non-tiered run: no tier/member cooldown row exists; card-level
				// idle_watchdog backoff handles retries post-commit (M-1376).
				return false, policyRetryPending, zeroOutput, nil
			}
			return true, policyRetryPending, zeroOutput, nil
		}
	}
	return false, policyRetryPending, zeroOutput, nil
}

// runTierFailoverOnFailure implements M-914/M-1089/M-1100 post-commit tier
// failover (and deferred chat failure surfacing when no replacement can be
// enqueued). Mutates task.Context when superseded by a replacement.
func (s *TaskService) runTierFailoverOnFailure(
	ctx context.Context,
	task *db.AgentTaskQueue,
	retried *db.AgentTaskQueue,
	failureReason string,
	errMsg string,
	sessionID string,
	report protocol.TaskFailRequest,
	idleWatchdogWasted bool,
	noToolCallsStarted bool,
) bool {
	// M-1292/M-1332: count this failed run against the card for its agent
	// before any failover decision, so terminal refusals and same-tier retries
	// count too. Infrastructure faults (runtime down, restart, expired queue,
	// interrupted turn) say nothing about the tier, so they are not counted.
	breakerTripped := false
	if task.IssueID.Valid && task.TierID.Valid && task.AgentID.Valid && !tierRuntimeDownReasons[failureReason] {
		if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
			s.recordCardTierFailure(ctx, issue, task.AgentID, task.TierID)
			if updated, uerr := s.Queries.GetIssue(ctx, task.IssueID); uerr == nil {
				breakerTripped = cardTierFailureCounts(updated, task.AgentID)[util.UUIDToString(task.TierID)] >= cardTierFailureThreshold
			}
		} else {
			slog.Warn("tier pin: load card for failure count failed",
				"task_id", util.UUIDToString(task.ID), "error", ierr)
		}
	}
	zeroOutput := noToolCallsStarted && report.OutputBytes <= 0
	failedOver := false
	chatFailoverDeferred := task.ChatSessionID.Valid && retried == nil &&
		tierFailoverEligible(*task, failureReason, false, idleWatchdogWasted, zeroOutput)
	breakerFailover := breakerTripped && retried == nil && !task.TierExplicit && !task.AutopilotRunID.Valid && !task.ChatSessionID.Valid
	if tierFailoverEligible(*task, failureReason, retried != nil, idleWatchdogWasted, zeroOutput) || breakerFailover {
		ev := turnInterruptedEvidence{SessionID: sessionID, UnfinishedToolCalls: report.UnfinishedToolCalls, ZeroOutput: zeroOutput}
		var replacementID string
		var ok bool
		if task.AutopilotRunID.Valid {
			replacementID, ok = s.failoverAutopilotTierRun(ctx, *task, failureReason, ev)
		} else if task.ChatSessionID.Valid {
			replacementID, ok = s.failoverChatTierRun(ctx, *task, failureReason, ev)
		} else {
			replacementID, ok = s.failoverTierRun(ctx, *task, failureReason, ev)
		}
		if ok {
			failedOver = true
			task.Context = withFailoverSuperseded(task.Context, replacementID)
		}
	}
	// M-1332: if no healthy fallback tier took over (and no retry is pending)
	// and this tier hit the 2-failure circuit breaker threshold, escalate once
	// to Claude Arc when resolution with exclusions finds no healthy tier.
	if !failedOver && retried == nil && task.IssueID.Valid && task.TierID.Valid && task.AgentID.Valid && !tierRuntimeDownReasons[failureReason] {
		s.maybeEscalateCardTierFailure(ctx, task.IssueID, task.AgentID, task.TierID, failureReason)
	}
	// M-1376: repeated zero-output idle_watchdog stops on non-tiered or
	// fallback-less runs (including single-member local tiers when no healthy
	// alternate tier took over) get card-level exponential backoff + 2-strike
	// escalation instead of immediate ~2m45s retry storms. When failedOver is
	// true, M-1079 local-member failover semantics remain completely untouched.
	if idleWatchdogWasted && !failedOver && retried == nil && task.IssueID.Valid && task.AgentID.Valid {
		s.handleFallbacklessIdleWatchdogStop(ctx, *task, failureReason)
	}
	// M-1244: a terminal prompt-policy refusal on a Freebuff runtime must not
	// leave the card runnable on the same Freebuff runtime. When no
	// non-Freebuff tier could take over, block the issue instead of letting
	// the next sweep/trigger re-run it.
	if !failedOver && failureReason == taskfailure.ReasonPromptPolicyRefused.String() && task.IssueID.Valid {
		freebuff := false
		if task.RuntimeID.Valid {
			if rt, rerr := s.Queries.GetAgentRuntime(ctx, task.RuntimeID); rerr == nil {
				freebuff = isFreebuffRuntime(rt)
			}
		}
		if freebuff {
			if issue, ierr := s.Queries.GetIssue(ctx, task.IssueID); ierr == nil {
				if _, uerr := s.Queries.UpdateIssueStatus(ctx, db.UpdateIssueStatusParams{
					ID:           task.IssueID,
					Status:       "blocked",
					WorkspaceID:  issue.WorkspaceID,
					SourceTaskID: task.ID,
				}); uerr != nil {
					slog.Warn("tier failover: block issue on terminal freebuff refusal failed",
						"task_id", util.UUIDToString(task.ID), "issue_id", util.UUIDToString(task.IssueID), "error", uerr)
				}
			}
		}
	}

	if chatFailoverDeferred && !failedOver {
		if rerr := s.Queries.ReleaseOnboardingKickoffFromTask(ctx, chatInputOwnerID(*task)); rerr != nil {
			slog.Warn("chat failover fallback: release onboarding kickoff failed",
				"task_id", util.UUIDToString(task.ID), "error", rerr)
		}
		if !IsProjectKickoffTask(*task) {
			msg, cerr := createAssistantChatMessage(ctx, s.Queries, db.CreateChatMessageParams{
				ID:            dbid.NewV7(),
				ChatSessionID: task.ChatSessionID,
				Role:          "assistant",
				Content:       redact.Text(errMsg),
				TaskID:        task.ID,
				FailureReason: pgtype.Text{String: failureReason, Valid: failureReason != ""},
				ElapsedMs:     computeChatElapsedMs(*task),
			})
			if cerr != nil {
				slog.Warn("chat failover fallback: write chat failure outcome failed",
					"task_id", util.UUIDToString(task.ID), "error", cerr)
			} else if cs, err := s.Queries.GetChatSession(ctx, task.ChatSessionID); err == nil && cs.IsProjectMain {
				s.publishProjectChatActivity(ctx, cs, msg.ID)
			}
		}
	}
	return failedOver
}

// WasCorrectedTask reports whether a run starts from a correction (M-604):
// the enqueue stamped context.was_corrected. Read at claim time, so no
// enqueue signature carries the knowledge and no extra claim query is needed.
func WasCorrectedTask(task db.AgentTaskQueue) bool {
	var context struct {
		Corrected bool `json:"was_corrected"`
	}
	return json.Unmarshal(task.Context, &context) == nil && context.Corrected
}

// ReconciliationNoteTask returns the failover reconciliation note stamped
// into this task's context by an interrupted predecessor turn (M-1100),
// or "" for ordinary runs. The claim path forwards it to the daemon,
// whose prompt renders it so the replacement verifies the state of the
// unfinished tool calls before repeating side effects.
func ReconciliationNoteTask(task db.AgentTaskQueue) string {
	var context struct {
		Note string `json:"reconciliation_note"`
	}
	if json.Unmarshal(task.Context, &context) != nil {
		return ""
	}
	return context.Note
}

// statusChangeDetails is the from/to of an issue status_changed activity.
type statusChangeDetails struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// commentWasCorrection reports whether a member comment starts a correction
// run (M-604 trigger 4): the comment is member-authored, and the card's
// latest terminal run failed or the card was just sent back. Agent and
// system comments (worker chatter, stage-cascade wakes) never count, and a
// member comment on a healthy card is discussion, not correction. Any lookup
// failure reads as "not a correction" — the flag is a hint, never a gate.
func (s *TaskService) commentWasCorrection(ctx context.Context, issue db.Issue, triggerCommentID pgtype.UUID) bool {
	if s == nil || s.Queries == nil {
		return false
	}
	comment, err := s.Queries.GetCommentInWorkspace(ctx, db.GetCommentInWorkspaceParams{
		ID:          triggerCommentID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil || comment.AuthorType != "member" {
		return false
	}
	if status, err := s.Queries.GetLatestTerminalTaskStatusForIssue(ctx, issue.ID); err == nil && status == "failed" {
		return true
	}
	raw, err := s.Queries.GetLatestStatusChangeDetails(ctx, issue.ID)
	if err != nil || len(raw) == 0 {
		return false
	}
	var details statusChangeDetails
	if err := json.Unmarshal(raw, &details); err != nil {
		return false
	}
	return s.isBackStepCorrection(ctx, details.From, issue)
}

// armSweeperTierCooldownsInTx implements M-853 sweeper/startup-recovery
// cooldown arming inside terminateTasksInTx.
func armSweeperTierCooldownsInTx(ctx context.Context, qtx *db.Queries, failed []db.AgentTaskQueue) error {
	for _, task := range failed {
		if task.Status != "failed" {
			continue
		}
		if err := armTierCooldownInTx(ctx, qtx, task, task.FailureReason.String, task.Error.String, false); err != nil {
			return err
		}
	}
	return nil
}

// propagateSweeperCooldownsAfterCommitMMX carries the cooldowns armed above to
// the other workspaces sharing the machine, once the failing transaction has
// committed.
func (s *TaskService) propagateSweeperCooldownsAfterCommitMMX(ctx context.Context, tasks []db.AgentTaskQueue) {
	var cooled []db.AgentTaskQueue
	for _, task := range tasks {
		if task.Status == "failed" {
			cooled = append(cooled, task)
		}
	}
	s.propagateMachineCooldownAfterCommitMMX(ctx, cooled)
}

// trySweeperTierFailover implements M-914/M-853 tier failover for sweeper-failed
// tasks in HandleFailedTasks.
func (s *TaskService) trySweeperTierFailover(ctx context.Context, t db.AgentTaskQueue, failureReason string, retryPending bool) bool {
	// M-1332: count sweeper-failed runs toward the card's 2-failure circuit
	// breaker too (excluding infrastructure faults in tierRuntimeDownReasons).
	countCardFailure := t.IssueID.Valid && t.TierID.Valid && t.AgentID.Valid && !tierRuntimeDownReasons[failureReason]
	breakerTripped := false
	if countCardFailure {
		if issue, ierr := s.Queries.GetIssue(ctx, t.IssueID); ierr == nil {
			s.recordCardTierFailure(ctx, issue, t.AgentID, t.TierID)
			if updated, uerr := s.Queries.GetIssue(ctx, t.IssueID); uerr == nil {
				breakerTripped = cardTierFailureCounts(updated, t.AgentID)[util.UUIDToString(t.TierID)] >= cardTierFailureThreshold
			}
		} else {
			slog.Warn("tier pin: load card for sweeper failure count failed",
				"task_id", util.UUIDToString(t.ID), "error", ierr)
		}
	}
	breakerFailover := breakerTripped && !t.TierExplicit && !t.AutopilotRunID.Valid && !t.ChatSessionID.Valid
	if retryPending || (!tierFailoverEligible(t, failureReason, false, false, false) && !breakerFailover) {
		if !retryPending && countCardFailure {
			s.maybeEscalateCardTierFailure(ctx, t.IssueID, t.AgentID, t.TierID, failureReason)
		}
		return false
	}
	ev := turnInterruptedEvidence{SessionID: t.SessionID.String}
	_, ok := s.failoverTierRun(ctx, t, failureReason, ev)
	if !ok && countCardFailure {
		s.maybeEscalateCardTierFailure(ctx, t.IssueID, t.AgentID, t.TierID, failureReason)
	}
	return ok
}

// createFailTaskRetryIfAllowedMMX creates the fail-path retry child unless the
// card's 2-failure circuit breaker would trip on this failure (M-1332).
// Extracted from task.go to keep upstream diff shrinking.
func (s *TaskService) createFailTaskRetryIfAllowedMMX(
	ctx context.Context,
	qtx *db.Queries,
	t db.AgentTaskQueue,
	taskID pgtype.UUID,
	failureReason string,
	retryFireAt pgtype.Timestamptz,
	retryMaxAttempts pgtype.Int4,
	retryOverlay runtimeMCPOverlayData,
) (db.AgentTaskQueue, error) {
	if t.IssueID.Valid && t.AgentID.Valid && t.TierID.Valid && !tierRuntimeDownReasons[failureReason] {
		if cardTierWouldExceedBreaker(ctx, qtx, t.IssueID, t.AgentID, t.TierID) {
			slog.Info("fail task auto-retry skipped: tier hit 2-failure circuit breaker",
				"task_id", util.UUIDToString(taskID),
				"issue_id", util.UUIDToString(t.IssueID),
				"agent_id", util.UUIDToString(t.AgentID),
				"tier_id", util.UUIDToString(t.TierID),
			)
			return db.AgentTaskQueue{}, pgx.ErrNoRows
		}
	}
	if t.IssueID.Valid && t.AgentID.Valid && failureReason == taskfailure.ReasonIdleWatchdog.String() {
		if cardIdleWatchdogWouldExceedBreaker(ctx, qtx, t.IssueID, t.AgentID) {
			slog.Info("fail task auto-retry skipped: idle_watchdog hit 2-failure circuit breaker",
				"task_id", util.UUIDToString(taskID),
				"issue_id", util.UUIDToString(t.IssueID),
				"agent_id", util.UUIDToString(t.AgentID),
			)
			return db.AgentTaskQueue{}, pgx.ErrNoRows
		}
	}
	if _, err := qtx.LockAgentForTaskEnqueue(ctx, t.AgentID); err != nil {
		return db.AgentTaskQueue{}, err
	}
	return qtx.CreateRetryTask(ctx, db.CreateRetryTaskParams{
		NewTaskID:            dbid.NewV7(),
		ID:                   taskID,
		FireAt:               retryFireAt,
		MaxAttempts:          retryMaxAttempts,
		RuntimeMcpOverlay:    retryOverlay.Overlay,
		RuntimeConnectedApps: retryOverlay.ConnectedApps,
	})
}

// createAutoRetryTaskIfAllowedMMX creates the sweeper auto-retry child unless
// the card's 2-failure circuit breaker would trip on this failure (M-1332).
// Extracted from task.go to keep upstream diff shrinking.
func (s *TaskService) createAutoRetryTaskIfAllowedMMX(
	ctx context.Context,
	qtx *db.Queries,
	parent db.AgentTaskQueue,
	reason string,
	retryFireAt pgtype.Timestamptz,
	runtimeMCPOverlay runtimeMCPOverlayData,
) (db.AgentTaskQueue, error) {
	if parent.IssueID.Valid && parent.AgentID.Valid && parent.TierID.Valid && !tierRuntimeDownReasons[reason] {
		if cardTierWouldExceedBreaker(ctx, qtx, parent.IssueID, parent.AgentID, parent.TierID) {
			slog.Info("task auto-retry skipped: tier hit 2-failure circuit breaker",
				"parent_task_id", util.UUIDToString(parent.ID),
				"issue_id", util.UUIDToString(parent.IssueID),
				"agent_id", util.UUIDToString(parent.AgentID),
				"tier_id", util.UUIDToString(parent.TierID),
			)
			return db.AgentTaskQueue{}, pgx.ErrNoRows
		}
	}
	if parent.IssueID.Valid && parent.AgentID.Valid && reason == taskfailure.ReasonIdleWatchdog.String() {
		if cardIdleWatchdogWouldExceedBreaker(ctx, qtx, parent.IssueID, parent.AgentID) {
			slog.Info("task auto-retry skipped: idle_watchdog hit 2-failure circuit breaker",
				"parent_task_id", util.UUIDToString(parent.ID),
				"issue_id", util.UUIDToString(parent.IssueID),
				"agent_id", util.UUIDToString(parent.AgentID),
			)
			return db.AgentTaskQueue{}, pgx.ErrNoRows
		}
	}
	if _, err := qtx.LockAgentForTaskEnqueue(ctx, parent.AgentID); err != nil {
		return db.AgentTaskQueue{}, err
	}
	return qtx.CreateRetryTask(ctx, db.CreateRetryTaskParams{
		NewTaskID:            dbid.NewV7(),
		ID:                   parent.ID,
		FireAt:               retryFireAt,
		MaxAttempts:          pgtype.Int4{Int32: retryAttemptCeiling(reason, parent.MaxAttempts), Valid: true},
		RuntimeMcpOverlay:    runtimeMCPOverlay.Overlay,
		RuntimeConnectedApps: runtimeMCPOverlay.ConnectedApps,
	})
}

// delegatedFailureRecoveryBlockedForQuotaMMX reports whether a delegated
// failure recovery wake must defer because the failed run is inside a provider
// quota backoff window (M-989). Extracted from task.go to shrink upstream diff.
func delegatedFailureRecoveryBlockedForQuotaMMX(failed db.AgentTaskQueue, coordinatorID pgtype.UUID) bool {
	failedReason, failedErr := failedTaskFailure(failed)
	failedAt := time.Now()
	if failed.CompletedAt.Valid {
		failedAt = failed.CompletedAt.Time
	}
	if _, blocked := delegatedQuotaBackoffMMX(failedReason, failedErr, failedAt, time.Now()); blocked {
		slog.Info("delegated failure recovery deferred for provider quota backoff",
			"failed_task_id", util.UUIDToString(failed.ID),
			"coordinator_agent_id", util.UUIDToString(coordinatorID),
		)
		return true
	}
	return false
}

// failedTaskFailure extracts the persisted failure_reason/error pair used by
// the quota backoff gates (M-989).
func failedTaskFailure(failed db.AgentTaskQueue) (reason, errMsg string) {
	if failed.FailureReason.Valid {
		reason = failed.FailureReason.String
	}
	if failed.Error.Valid {
		errMsg = failed.Error.String
	}
	return reason, errMsg
}
