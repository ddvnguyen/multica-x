// Package service — ask/plan timeout handling.
//
// M-709 replaced M-332's escalation ladder. A timeout no longer wakes an agent
// and no longer posts an automatic system comment: the project lead had no
// verdict authority over a plan, and an Owner-only ask only burned a lead run
// to say so. What remains at the full timeout is either
//
//   - a quiet settle — one transaction that locks the evidence row and stamps
//     `escalated_at` once, so the sweeper stops re-scanning. The card stays
//     open, the plan stays in review, the parked task stays 'blocked'; or
//   - for an opt-in 'auto_approve' card, the defaults the asker declared are
//     applied atomically (AutoApproveParkedQuestionCard): answered_by_type
//     'auto_default', answered_by NULL, then the normal resume path.
//
// Two invariants the card demands and the tests pin:
//
//   - First answer wins. AnswerQuestionCard's CAS is on status='open' and the
//     settle path never writes the status, so a human answer before, during or
//     after the deadline records exactly one answer.
//   - Settling happens once. The CAS on `escalated_at IS NULL` means a second
//     sweep round (or a racing one) sees no row and does nothing.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// errParkedAskPlanNotSettleable aborts the settle transaction as a no-op,
// never a failure: the row is gone, no longer parked as an ask/plan, its
// evidence is no longer open, or it was already handled — i.e. a human
// answered (first answer wins), another path cancelled it, or a previous round
// already stamped it. Callers map it to (false, nil).
var errParkedAskPlanNotSettleable = errors.New("parked ask/plan is not settleable")

// SettleParkedAskPlanTask marks one parked ask/plan whose timeout has passed as
// handled, with no agent run and no comment (M-709). One transaction locks the
// evidence row and stamps escalated_at with a once-only CAS. `escalated_at` is
// now only the sweeper's "timeout handled" marker; it no longer implies a lead
// was woken.
//
// settleAutoApprove opts an 'auto_approve' card into this quiet settle. The
// sweeper only does that when the issue/project is already closed, so the
// deadline must not resume work; the normal auto-approve path answers the card
// instead and never calls this with true.
//
// Returns (true, nil) when this call settled, (false, nil) when the row was not
// a settleable park, and an error only for real failures.
func (s *TaskService) SettleParkedAskPlanTask(ctx context.Context, taskID pgtype.UUID, settleAutoApprove bool) (bool, error) {
	var task db.AgentTaskQueue
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		loaded, err := qtx.GetAgentTask(ctx, taskID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errParkedAskPlanNotSettleable
		}
		if err != nil {
			return fmt.Errorf("load parked task: %w", err)
		}
		if loaded.Status != "blocked" || !loaded.WaitReason.Valid || loaded.WaitReason.String != WaitReasonAskPlan {
			return errParkedAskPlanNotSettleable
		}

		// The gate is the evidence ROW itself. Locking it keeps the settle's
		// stamp and a concurrent AnswerQuestionCard / ReviewPlan from
		// interleaving: whichever commits first wins, and the other's status
		// CAS matches no row. Anything else (answered, withdrawn, verdicted,
		// unknown kind, missing ref) is a no-op.
		if !loaded.TriggerEvidenceKind.Valid || !loaded.TriggerEvidenceRefID.Valid {
			slog.Warn("ask/plan settle skipped: parked task carries no evidence ref",
				"task_id", util.UUIDToString(loaded.ID), "issue_id", util.UUIDToString(loaded.IssueID))
			return errParkedAskPlanNotSettleable
		}
		switch loaded.TriggerEvidenceKind.String {
		case EvidenceQuestionAnswer:
			card, err := qtx.GetAgentQuestionCardForUpdate(ctx, loaded.TriggerEvidenceRefID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errParkedAskPlanNotSettleable
			}
			if err != nil {
				return fmt.Errorf("lock parked question card: %w", err)
			}
			if card.Status != "open" || card.EscalatedAt.Valid {
				return errParkedAskPlanNotSettleable
			}
			if card.TimeoutAction == "auto_approve" && !settleAutoApprove {
				// The deadline is a real answer for this card, not a settle.
				return errParkedAskPlanNotSettleable
			}
			if _, err := qtx.EscalateAgentQuestionCard(ctx, card.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errParkedAskPlanNotSettleable
				}
				return fmt.Errorf("settle question card: %w", err)
			}
		case EvidencePlanVerdict:
			plan, err := qtx.GetAgentPlanForUpdate(ctx, loaded.TriggerEvidenceRefID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errParkedAskPlanNotSettleable
			}
			if err != nil {
				return fmt.Errorf("lock parked plan: %w", err)
			}
			if plan.Status != "in_review" || plan.EscalatedAt.Valid {
				return errParkedAskPlanNotSettleable
			}
			if _, err := qtx.EscalateAgentPlan(ctx, plan.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errParkedAskPlanNotSettleable
				}
				return fmt.Errorf("settle plan: %w", err)
			}
		default:
			slog.Warn("ask/plan settle skipped: unknown evidence kind",
				"task_id", util.UUIDToString(loaded.ID), "kind", loaded.TriggerEvidenceKind.String)
			return errParkedAskPlanNotSettleable
		}

		task = loaded
		return nil
	})
	if errors.Is(err, errParkedAskPlanNotSettleable) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("settle parked ask/plan: %w", err)
	}

	slog.Info("parked ask/plan timeout settled without an agent wake",
		"task_id", util.UUIDToString(task.ID),
		"issue_id", util.UUIDToString(task.IssueID),
		"evidence_kind", task.TriggerEvidenceKind.String,
	)
	return true, nil
}

// errParkedAskPlanNotRemindable aborts the reminder transaction as a no-op,
// never a failure: the row is gone, no longer parked as an ask/plan, its
// evidence is no longer open, or it was already reminded. Callers map it to
// (false, nil).
var errParkedAskPlanNotRemindable = errors.New("parked ask/plan is not remindable")

// RemindParkedAskPlanTask fires the M-362 mid-timeout reminder for one parked
// ask/plan: one transaction — task re-check, the evidence row locked, and a
// once-only CAS that stamps reminded_at — then post-commit one inbox bump per
// workspace member reusing the park's type and evidence details, with
// details stamped `reminder: true`. The card stays open, the plan stays in
// review, the parked task stays 'blocked'. M-131 is untouched: escalation
// keeps its own stamp and path.
//
// Returns (true, nil) when this call reminded, (false, nil) when the row was
// not a remindable park (including "already answered" and "already
// reminded"), and an error only for real failures.
func (s *TaskService) RemindParkedAskPlanTask(ctx context.Context, taskID pgtype.UUID, timeoutSeconds int) (bool, error) {
	var task db.AgentTaskQueue
	var isPlan, autoApprove bool
	var cardID, planID string
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		loaded, err := qtx.GetAgentTask(ctx, taskID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errParkedAskPlanNotRemindable
		}
		if err != nil {
			return fmt.Errorf("load parked task: %w", err)
		}
		if loaded.Status != "blocked" || !loaded.WaitReason.Valid || loaded.WaitReason.String != WaitReasonAskPlan {
			return errParkedAskPlanNotRemindable
		}
		if !loaded.TriggerEvidenceKind.Valid || !loaded.TriggerEvidenceRefID.Valid {
			slog.Warn("ask/plan reminder skipped: parked task carries no evidence ref",
				"task_id", util.UUIDToString(loaded.ID), "issue_id", util.UUIDToString(loaded.IssueID))
			return errParkedAskPlanNotRemindable
		}
		switch loaded.TriggerEvidenceKind.String {
		case EvidenceQuestionAnswer:
			card, err := qtx.GetAgentQuestionCardForUpdate(ctx, loaded.TriggerEvidenceRefID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errParkedAskPlanNotRemindable
			}
			if err != nil {
				return fmt.Errorf("lock parked question card: %w", err)
			}
			if card.Status != "open" {
				return errParkedAskPlanNotRemindable
			}
			if card.RemindedAt.Valid {
				return errParkedAskPlanNotRemindable
			}
			if _, err := qtx.RemindAgentQuestionCard(ctx, card.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errParkedAskPlanNotRemindable
				}
				return fmt.Errorf("remind question card: %w", err)
			}
			cardID = util.UUIDToString(card.ID)
			autoApprove = card.TimeoutAction == "auto_approve"
		case EvidencePlanVerdict:
			plan, err := qtx.GetAgentPlanForUpdate(ctx, loaded.TriggerEvidenceRefID)
			if errors.Is(err, pgx.ErrNoRows) {
				return errParkedAskPlanNotRemindable
			}
			if err != nil {
				return fmt.Errorf("lock parked plan: %w", err)
			}
			if plan.Status != "in_review" {
				return errParkedAskPlanNotRemindable
			}
			if plan.RemindedAt.Valid {
				return errParkedAskPlanNotRemindable
			}
			if _, err := qtx.RemindAgentPlan(ctx, plan.ID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errParkedAskPlanNotRemindable
				}
				return fmt.Errorf("remind plan: %w", err)
			}
			isPlan = true
			planID = util.UUIDToString(plan.ID)
		default:
			slog.Warn("ask/plan reminder skipped: unknown evidence kind",
				"task_id", util.UUIDToString(loaded.ID), "kind", loaded.TriggerEvidenceKind.String)
			return errParkedAskPlanNotRemindable
		}
		task = loaded
		return nil
	})
	if errors.Is(err, errParkedAskPlanNotRemindable) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remind parked ask/plan: %w", err)
	}
	s.remindAskPlanMembers(ctx, task, isPlan, cardID, planID, timeoutSeconds, autoApprove)
	return true, nil
}

// remindAskPlanMembers delivers the reminder bump post-commit: one inbox row
// per workspace member, reusing the park's type and evidence details with
// `reminder: true` stamped in, so the row renders like the original ask but
// never collides with its evidence identity. Best-effort like every inbox
// housekeeping path: a failure logs and the stamp stands (the Owner can still
// answer from the original row).
func (s *TaskService) remindAskPlanMembers(ctx context.Context, task db.AgentTaskQueue, isPlan bool, cardID, planID string, timeoutSeconds int, autoApprove bool) {
	issue, err := s.Queries.GetIssue(ctx, task.IssueID)
	if err != nil {
		slog.Warn("ask/plan reminder: load issue failed",
			"task_id", util.UUIDToString(task.ID), "issue_id", util.UUIDToString(task.IssueID), "error", err)
		return
	}
	members, err := s.Queries.ListMembers(ctx, issue.WorkspaceID)
	if err != nil {
		slog.Warn("ask/plan reminder: list members failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
		return
	}
	notifType := "agent_question"
	detailsMap := map[string]any{"card_id": cardID, "reminder": true}
	title := "Reminder: the agent is still waiting for your answer"
	body := "waiting with no answer yet"
	switch {
	case isPlan:
		notifType = "plan_review"
		detailsMap = map[string]any{"plan_id": planID, "reminder": true}
		title = "Reminder: the agent is still waiting for your plan verdict"
	case autoApprove:
		// M-709: warn that silence is about to become a decision.
		title = "Reminder: this question will auto-approve its default unless you answer"
		body = "the declared default is applied when the timeout ends"
	}
	details, err := json.Marshal(detailsMap)
	if err != nil {
		slog.Warn("ask/plan reminder: details encode failed", "error", err)
		return
	}
	detailsJSON := json.RawMessage(details)
	for _, m := range members {
		_, _, err := inbox.Deliver(ctx, s.Queries, s.Bus, inbox.Notification{Params: db.CreateInboxItemParams{
			ID:            dbid.NewV7(),
			WorkspaceID:   issue.WorkspaceID,
			RecipientType: "member",
			RecipientID:   m.UserID,
			Type:          notifType,
			Severity:      "action_required",
			IssueID:       issue.ID,
			Title:         title,
			Body:          pgtype.Text{String: body, Valid: true},
			ActorType:     pgtype.Text{String: "system", Valid: true},
			Details:       detailsJSON,
		}})
		if err != nil {
			slog.Warn("ask/plan reminder: inbox creation failed",
				"issue_id", util.UUIDToString(issue.ID), "error", err)
			continue
		}
	}
	slog.Info("parked ask/plan reminded",
		"task_id", util.UUIDToString(task.ID),
		"issue_id", util.UUIDToString(task.IssueID),
		"timeout_seconds", timeoutSeconds,
	)
}
