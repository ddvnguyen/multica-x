package service

// M-695: tier failover on a provider refusal.
//
// Before this, a quota/capacity failure only armed a cooldown; the run was
// lost and nothing re-dispatched it. The next trigger — often days later —
// resolved the agent's tiers again and, with the cooled member's window long
// expired, picked the same exhausted provider. A Role could sit idle through a
// whole weekly window with a healthy second tier selected (M-175).
//
// Now one failure hands the work to the next eligible tier, once per failure,
// through the ordinary resolver. The chain cannot loop: every replacement cools
// the member it just failed on, and the resolver refuses a tier set with no
// eligible member left (errNoTierCapacity), which ends the chain.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// tierFailoverEligible is the decision table for handing a failed run to the
// agent's next tier. It is pure so every guard is testable without a database.
//
// Only an auto-resolved tier run fails over:
//   - an explicit `@agent#tier` pick is the sender's instruction, never a
//     fallback (M-359);
//   - a plain Agent has no tier to fall back to;
//   - a chat turn has its own retry/error surface, and re-running it outside
//     that surface would double-speak in the transcript;
//   - an autopilot run is scheduled by its own rule, not by the issue's queue;
//   - a reason outside the two provider refusals, the three runtime-down
//     reasons, or a wasted silent stop (which is a provider refusal over a
//     transport that swallows the 429) is about the work, not the provider,
//     so another tier would fail the same way;
//   - retried is true when the auto-retry path already produced a child — two
//     successors for one failure would double the work.
func tierFailoverEligible(task db.AgentTaskQueue, failureReason string, retried, idleWatchdogWasted bool) bool {
	if retried {
		return false
	}
	if !tierResettingReasons[failureReason] && !tierRuntimeDownReasons[failureReason] && !idleWatchdogWasted {
		return false
	}
	if !task.TierID.Valid || task.TierExplicit {
		return false
	}
	if task.ChatSessionID.Valid || task.AutopilotRunID.Valid {
		return false
	}
	return true
}

// failoverTierRun enqueues one replacement run for a failed auto-resolved tier
// run, through the same resolver a trigger uses: the member that just failed is
// cooling, so it is skipped and the next eligible tier (or member) is stamped.
//
// The replacement keeps the issue, the trigger comment, the coalesced comments
// and the originator, so it is the same turn of work continued on another
// provider rather than a new request.
//
// M-699: when the failed run was fired by a wakeup, its prompt context is the
// wakeup, not the trigger comment — the instruction and trigger facts live in
// handoff_note and context.wakeup_evidence. Both are carried over, or the next
// tier would not know what it was woken to do. The wakeup's *identity*
// (wakeup_id, wakeup_revision) is deliberately not copied: this replacement is
// not another fire of the rule. A row that claims to be one is refused once
// the rule is disabled (CheckClaim and ClaimAgentTask both gate on
// disabled_at), is cancelled as an unstarted wakeup run by Disable or an issue
// close, and would absorb the next fire's inputs through JoinWaitingWakeups
// instead of letting the rule start its own run. That is why the auto-retry
// path's verbatim context clone (CreateRetryTask) is not reused here: it
// copies the identity too, which is exactly what breaks this case.
//
// Every exit is best-effort: the failed task's own status is already committed,
// and a failover that cannot be enqueued must never turn that into an error.
func (s *TaskService) failoverTierRun(ctx context.Context, failed db.AgentTaskQueue, failureReason string) {
	if !failed.IssueID.Valid {
		return
	}
	agent, err := s.Queries.GetAgent(ctx, failed.AgentID)
	if err != nil {
		slog.Warn("tier failover: load agent failed",
			"task_id", util.UUIDToString(failed.ID), "error", err)
		return
	}
	issue, err := s.Queries.GetIssue(ctx, failed.IssueID)
	if err != nil {
		slog.Warn("tier failover: load issue failed",
			"task_id", util.UUIDToString(failed.ID), "error", err)
		return
	}
	// A run only ever acts inside its own workspace; a mismatch means the row
	// was moved or the ids are stale, and either way there is nothing to retry.
	if issue.WorkspaceID != agent.WorkspaceID {
		return
	}

	// The bound. The resolver is the single authority on which tier members are
	// eligible (enabled, online, not cooling, with a free slot), so asking it
	// before enqueueing is what makes "no eligible member → no new run" exact:
	// it reports errNoTierCapacity once the whole selected set is cooling.
	if rerr := s.resolveFailoverTier(ctx, agent, issue, failed.TriggerCommentID, failed.OriginatorUserID); rerr != nil {
		if !errors.Is(rerr, errNoTierCapacity) {
			slog.Warn("tier failover: resolve next tier failed",
				"task_id", util.UUIDToString(failed.ID), "error", rerr)
			return
		}
		slog.Info("tier failover skipped: no eligible tier member",
			"task_id", util.UUIDToString(failed.ID),
			"issue_id", util.UUIDToString(failed.IssueID),
			"agent_id", util.UUIDToString(failed.AgentID),
			"failure_reason", failureReason,
		)
		return
	}

	// Someone or something may already have queued this turn's successor (a
	// comment arrived while the run was failing, an operator reran it). The
	// replacement would only duplicate that run.
	if successor, herr := hasRunnableSuccessor(ctx, s.Queries, failed); herr != nil {
		slog.Warn("tier failover: successor check failed",
			"task_id", util.UUIDToString(failed.ID), "error", herr)
		return
	} else if successor {
		slog.Info("tier failover skipped: a successor is already pending",
			"task_id", util.UUIDToString(failed.ID),
			"issue_id", util.UUIDToString(failed.IssueID),
		)
		return
	}

	// M-699: a wakeup-fired run's prompt is its wakeup note, not the trigger
	// comment. Carry the rendered note and the structured facts, minus the
	// wakeup identity (see the doc comment).
	handoffNote, extraContext := failoverInheritedWakeupContext(failed)

	// M-853: stamp where this replacement came from so the UI can explain the
	// switch ("switched from X: quota / runtime down"). The failed member's
	// tier name is loaded best-effort; an empty name degrades to the tier id.
	tierName := ""
	if failed.TierID.Valid {
		if mt, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          failed.TierID,
			WorkspaceID: agent.WorkspaceID,
		}); err == nil {
			tierName = mt.Name
		}
	}
	failoverFrom := map[string]any{
		"tier_id":     util.UUIDToString(failed.TierID),
		"tier_name":   tierName,
		"runtime_id":  util.UUIDToString(failed.RuntimeID),
		"reason":      failureReason,
	}
	merged := map[string]any{}
	if len(extraContext) > 0 {
		_ = json.Unmarshal(extraContext, &merged)
	}
	if _, ok := merged["failover_of_task_id"]; !ok {
		merged["failover_of_task_id"] = util.UUIDToString(failed.ID)
	}
	merged["failover_from"] = failoverFrom
	if b, err := json.Marshal(merged); err == nil {
		extraContext = b
	}

	replacement, err := s.enqueueIssueTaskWithCommentPlanAndOverride(
		ctx,
		issue,
		failed.TriggerCommentID,
		failed.CoalescedCommentIds,
		false, // forceFreshSession: the new tier has no session to resume
		handoffNote,
		failed.OriginatorUserID,
		pgtype.UUID{},        // rerunOfTaskID: a failover is not a manual rerun
		pgtype.Timestamptz{}, // fireAt: dispatch now
		OriginDerived,        // a failover is derived from the failed run, not named by a person
		false,                // freshRerun
		false,                // wasCorrected
		TierTriggerOverride{},
		extraContext,
	)
	if err != nil {
		switch {
		case errors.Is(err, errNoTierCapacity),
			errors.Is(err, ErrIssueInTriage),
			errors.Is(err, ErrDuplicatePendingTask):
			// Expected outcomes, each already logged where it is decided.
			slog.Info("tier failover not enqueued",
				"task_id", util.UUIDToString(failed.ID),
				"error", err,
			)
		default:
			slog.Warn("tier failover: enqueue failed",
				"task_id", util.UUIDToString(failed.ID),
				"issue_id", util.UUIDToString(failed.IssueID),
				"error", err,
			)
		}
		return
	}

	slog.Info("tier failover enqueued",
		"failed_task_id", util.UUIDToString(failed.ID),
		"replacement_task_id", util.UUIDToString(replacement.ID),
		"issue_id", util.UUIDToString(failed.IssueID),
		"agent_id", util.UUIDToString(failed.AgentID),
		"failed_tier_id", util.UUIDToString(failed.TierID),
		"replacement_tier_id", util.UUIDToString(replacement.TierID),
		"replacement_member_id", util.UUIDToString(replacement.TierMemberID),
		"failure_reason", failureReason,
	)
}

// resolveFailoverTier asks the same decision point the replacement enqueue
// uses whether an eligible tier member remains, and reports errNoTierCapacity
// when none does. A Role's tiers come from the role-keyed index (M-499), not
// agent_tier, so resolving it through the use_tiers-only resolver would always
// look empty and silently disable failover for exactly the Role runs the
// feature exists for. The trigger comment carries the M-662 soft thread
// preference, so the check sees the tier the enqueue would actually pick.
func (s *TaskService) resolveFailoverTier(ctx context.Context, agent db.Agent, issue db.Issue, triggerCommentID, requester pgtype.UUID) error {
	override := s.withRoleThreadTierPreference(ctx, agent, triggerCommentID, TierTriggerOverride{})
	// queuedOnly is the resolver's "no member has capacity": the enqueue would
	// still insert a parked row, which is not a replacement run.
	_, _, queuedOnly, err := s.applyTierResolutionWithOverride(ctx, agent, issue.ID, issue.Properties, override, requester)
	if err != nil {
		return err
	}
	if queuedOnly {
		return errNoTierCapacity
	}
	return nil
}

// failoverInheritedWakeupContext returns the prompt context a replacement must
// inherit from a wakeup-fired run: the rendered handoff note (instruction plus
// trigger facts) and the structured wakeup_evidence, tagged with the task it
// came from. It returns nothing for an ordinary run, whose trigger comment is
// already carried and whose note belongs to the failed run.
//
// wakeup_id/wakeup_revision/wakeup_chain are intentionally omitted: CheckClaim
// treats a context with wakeup_id as a live wakeup run and refuses it once the
// rule is spent or disabled, and the wakeup lifecycle queries cancel unstarted
// rows that carry it. The payload is what the replacement needs; the
// authorization was already spent by the run that failed.
func failoverInheritedWakeupContext(failed db.AgentTaskQueue) (string, []byte) {
	var source struct {
		WakeupID string          `json:"wakeup_id"`
		Evidence json.RawMessage `json:"wakeup_evidence"`
	}
	if err := json.Unmarshal(failed.Context, &source); err != nil || source.WakeupID == "" {
		return "", nil
	}
	inherited := map[string]any{"failover_of_task_id": util.UUIDToString(failed.ID)}
	if len(source.Evidence) > 0 && string(source.Evidence) != "null" {
		inherited["wakeup_evidence"] = source.Evidence
	}
	raw, err := json.Marshal(inherited)
	if err != nil {
		return "", nil
	}
	return failed.HandoffNote.String, raw
}
