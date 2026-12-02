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
//   - a reason outside the two provider refusals is about the work, not the
//     provider, so another tier would fail the same way;
//   - retried is true when the auto-retry path already produced a child — two
//     successors for one failure would double the work.
func tierFailoverEligible(task db.AgentTaskQueue, failureReason string, retried bool) bool {
	if retried || !tierResettingReasons[failureReason] {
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
// provider rather than a new request. It deliberately carries no wakeup context:
// a failover is not another fire of a wakeup, so its run is authorized as an
// ordinary derived tier run and stays claimable even once that wakeup is
// disabled or has spent its last fire.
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
	if _, rerr := s.resolveAgentTierForIssue(ctx, agent, issue.ID, issue.Properties); rerr != nil {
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

	replacement, err := s.enqueueIssueTaskWithCommentPlanAndOverride(
		ctx,
		issue,
		failed.TriggerCommentID,
		failed.CoalescedCommentIds,
		false, // forceFreshSession: the new tier has no session to resume
		"",    // handoffNote: the trigger's own note belongs to the failed run
		failed.OriginatorUserID,
		pgtype.UUID{},        // rerunOfTaskID: a failover is not a manual rerun
		pgtype.Timestamptz{}, // fireAt: dispatch now
		OriginDerived,        // a failover is derived from the failed run, not named by a person
		false,                // freshRerun
		false,                // wasCorrected
		TierTriggerOverride{},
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
