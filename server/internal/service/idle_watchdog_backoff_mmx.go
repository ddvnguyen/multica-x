package service

// M-1376: card-level backoff and 2-failure circuit breaker for repeated
// zero-output idle_watchdog / first-output watchdog stops on non-tiered
// (!TierID.Valid) or fallback-less runs (e.g. single-member local tiers where
// no healthy alternate tier/member exists).
//
// When a healthy alternate tier/member exists (M-1079), failoverTierRun sets
// failedOver=true and this path is skipped completely so local members are
// never cooled and failover stays immediate.
//
// State lives in issue metadata as primitive strings (matching tier_pin_mmx.go):
//   - idle_watchdog_strikes_<agentID>     = "<count>"
//   - idle_watchdog_retry_after_<agentID> = "<RFC3339>"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// cardIdleWatchdogThreshold is the number of consecutive zero-output
// idle_watchdog stops on a non-tiered or fallback-less run before automatic
// re-enqueues are capped and escalated once to Claude Arc / Architect.
const cardIdleWatchdogThreshold = 2

const (
	cardIdleWatchdogStrikesPrefix    = "idle_watchdog_strikes_"
	cardIdleWatchdogRetryAfterPrefix = "idle_watchdog_retry_after_"
)

// ErrIdleWatchdogCircuitBreaker is returned when an automatic enqueue is
// blocked because the (issue, agent) pair hit cardIdleWatchdogThreshold
// consecutive zero-output idle_watchdog stops with no healthy fallback tier.
var ErrIdleWatchdogCircuitBreaker = errors.New("idle watchdog circuit breaker open for issue and agent")

func cardIdleWatchdogStrikesKey(agentID pgtype.UUID) string {
	return cardIdleWatchdogStrikesPrefix + util.UUIDToString(agentID)
}

func cardIdleWatchdogRetryAfterKey(agentID pgtype.UUID) string {
	return cardIdleWatchdogRetryAfterPrefix + util.UUIDToString(agentID)
}

// cardIdleWatchdogStateAt reads agentID's consecutive zero-output
// idle_watchdog strike count and backoff deadline from issue metadata.
// active is true only when retryAfter is strictly after now.
func cardIdleWatchdogStateAt(issue db.Issue, agentID pgtype.UUID, now time.Time) (strikes int32, retryAfter time.Time, active bool) {
	md := util.JSONObjectOrEmpty(issue.Metadata)
	if raw, ok := md[cardIdleWatchdogStrikesKey(agentID)].(string); ok && strings.TrimSpace(raw) != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
			strikes = int32(n)
		}
	}
	if raw, ok := md[cardIdleWatchdogRetryAfterKey(agentID)].(string); ok && strings.TrimSpace(raw) != "" {
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
			retryAfter = t
			active = t.After(now)
		}
	}
	return strikes, retryAfter, active
}

// cardIdleWatchdogDecision evaluates whether an automatic enqueue or retry for
// (issue, agentID) must be deferred or stopped.
//   - block=true when strikes >= cardIdleWatchdogThreshold and backoff is active.
//   - deferTo is non-zero when backoff is active and block=false (strike 1).
func cardIdleWatchdogDecision(issue db.Issue, agentID pgtype.UUID, now time.Time) (deferTo time.Time, block bool, strikes int32) {
	strikes, retryAfter, active := cardIdleWatchdogStateAt(issue, agentID, now)
	if !active {
		return time.Time{}, false, strikes
	}
	if strikes >= cardIdleWatchdogThreshold {
		return retryAfter, true, strikes
	}
	return retryAfter, false, strikes
}

// cardIdleWatchdogWouldExceedBreaker reports whether one more zero-output
// idle_watchdog stop would reach cardIdleWatchdogThreshold.
func cardIdleWatchdogWouldExceedBreaker(ctx context.Context, q *db.Queries, issueID, agentID pgtype.UUID) bool {
	if q == nil || !issueID.Valid || !agentID.Valid {
		return false
	}
	issue, err := q.GetIssue(ctx, issueID)
	if err != nil {
		slog.Warn("idle watchdog breaker: load card for retry check failed",
			"issue_id", util.UUIDToString(issueID), "error", err)
		return false
	}
	strikes, _, _ := cardIdleWatchdogStateAt(issue, agentID, time.Now())
	return strikes+1 >= cardIdleWatchdogThreshold
}

// applyIssueEnqueueDeferralsMMX applies the M-1376 fallback-less idle_watchdog
// backoff/cap (automatic enqueues only; human actions bypass it) and the
// existing quota-wall deferral, keeping the later fire_at of the two. Kept in
// this fork-owned seam so upstream task.go shrinks instead of growing the
// fork diff ratchet.
func applyIssueEnqueueDeferralsMMX(issue db.Issue, agentID pgtype.UUID, humanAction bool, fireAt *pgtype.Timestamptz, quotaDefer quotaDeferral, createParams *db.CreateAgentTaskParams) error {
	if !humanAction {
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentID, fireAt, time.Now()); err != nil {
			return err
		}
	}
	if !fireAt.Valid {
		quotaDefer.apply(createParams, createParams.ExtraContext)
		return nil
	}
	if quotaDefer.fireAt.Valid && quotaDefer.fireAt.Time.After(fireAt.Time) {
		*fireAt = quotaDefer.fireAt
		quotaDefer.apply(createParams, createParams.ExtraContext)
	}
	return nil
}

// applyMentionEnqueueDeferralsMMX applies the M-1376 fallback-less
// idle_watchdog backoff/cap (automatic enqueues only; human actions bypass it)
// and quota-wall deferral on mention/router enqueues, keeping the later
// fire_at of the two.
func applyMentionEnqueueDeferralsMMX(issue db.Issue, agentID pgtype.UUID, humanAction, workflowHandoff bool, quotaDefer quotaDeferral, params *db.CreateAgentTaskParams) error {
	if workflowHandoff {
		return nil
	}
	if !humanAction {
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentID, &params.FireAt, time.Now()); err != nil {
			return err
		}
	}
	savedFireAt := params.FireAt
	quotaDefer.apply(params, params.ExtraContext)
	if savedFireAt.Valid && (!params.FireAt.Valid || savedFireAt.Time.After(params.FireAt.Time)) {
		params.FireAt = savedFireAt
	}
	return nil
}

// applyCardIdleWatchdogBackoffMMX enforces exponential backoff on strike 1 and
// stops automatic re-enqueue on strike >= cardIdleWatchdogThreshold while the
// backoff window is active. Manual reruns clear the keys beforehand via
// ClearCardTierFailuresForAgent.
func applyCardIdleWatchdogBackoffMMX(issue db.Issue, agentID pgtype.UUID, fireAt *pgtype.Timestamptz, now time.Time) error {
	deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentID, now)
	if block {
		slog.Warn("idle watchdog circuit breaker: blocking automatic re-enqueue",
			"issue_id", util.UUIDToString(issue.ID),
			"agent_id", util.UUIDToString(agentID),
			"strikes", strikes,
			"retry_after", deferTo.Format(time.RFC3339),
		)
		return ErrIdleWatchdogCircuitBreaker
	}
	if !deferTo.IsZero() && (!fireAt.Valid || deferTo.After(fireAt.Time)) {
		*fireAt = pgtype.Timestamptz{Time: deferTo, Valid: true}
		slog.Info("idle watchdog backoff: deferring re-enqueue",
			"issue_id", util.UUIDToString(issue.ID),
			"agent_id", util.UUIDToString(agentID),
			"strikes", strikes,
			"fire_at", deferTo.Format(time.RFC3339),
		)
	}
	return nil
}

// recordCardIdleWatchdogStop increments the card's consecutive zero-output
// idle_watchdog strike count for agentID and sets the exponential retry_after
// deadline using tierIdleWatchdogCooldown (30m -> 1h -> 2h -> 4h -> 6h).
func recordCardIdleWatchdogStop(ctx context.Context, q *db.Queries, issue db.Issue, agentID pgtype.UUID, now time.Time) (strikes int32, retryAfter time.Time, err error) {
	if q == nil || !issue.ID.Valid || !issue.WorkspaceID.Valid || !agentID.Valid {
		return 0, time.Time{}, nil
	}
	prev, _, _ := cardIdleWatchdogStateAt(issue, agentID, now)
	strikes = prev + 1
	retryAfter = now.Add(tierIdleWatchdogCooldown(strikes))

	strikesJSON, merr := json.Marshal(strconv.Itoa(int(strikes)))
	if merr != nil {
		return strikes, retryAfter, merr
	}
	retryAfterJSON, merr := json.Marshal(retryAfter.UTC().Format(time.RFC3339))
	if merr != nil {
		return strikes, retryAfter, merr
	}
	if _, err := q.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardIdleWatchdogStrikesKey(agentID),
		Value:       strikesJSON,
	}); err != nil {
		return strikes, retryAfter, fmt.Errorf("write idle_watchdog strikes: %w", err)
	}
	if _, err := q.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardIdleWatchdogRetryAfterKey(agentID),
		Value:       retryAfterJSON,
	}); err != nil {
		return strikes, retryAfter, fmt.Errorf("write idle_watchdog retry_after: %w", err)
	}
	return strikes, retryAfter, nil
}

// clearCardIdleWatchdogBackoffInTx clears the card's idle_watchdog strike and
// backoff keys (and escalation marker if a run succeeded). Best-effort.
func clearCardIdleWatchdogBackoffInTx(ctx context.Context, qtx *db.Queries, issue db.Issue, agentID pgtype.UUID) {
	if qtx == nil || !issue.ID.Valid || !issue.WorkspaceID.Valid || !agentID.Valid {
		return
	}
	md := util.JSONObjectOrEmpty(issue.Metadata)
	for _, key := range []string{cardIdleWatchdogStrikesKey(agentID), cardIdleWatchdogRetryAfterKey(agentID)} {
		if _, exists := md[key]; !exists {
			continue
		}
		if _, err := qtx.DeleteIssueMetadataKey(ctx, db.DeleteIssueMetadataKeyParams{
			ID:          issue.ID,
			WorkspaceID: issue.WorkspaceID,
			Key:         key,
		}); err != nil {
			slog.Warn("idle watchdog backoff: clear metadata key failed",
				"issue_id", util.UUIDToString(issue.ID), "key", key, "error", err)
		}
	}
}

// handleFallbacklessIdleWatchdogStop records exponential backoff and escalates
// once after cardIdleWatchdogThreshold consecutive zero-output idle_watchdog
// stops when no healthy alternate tier/member took over (!failedOver).
// Best-effort: metadata errors are logged and never fail the task transition.
func (s *TaskService) handleFallbacklessIdleWatchdogStop(ctx context.Context, task db.AgentTaskQueue, failureReason string) {
	if s == nil || s.Queries == nil || !task.IssueID.Valid || !task.AgentID.Valid {
		return
	}
	issue, err := s.Queries.GetIssue(ctx, task.IssueID)
	if err != nil {
		slog.Warn("idle watchdog backoff: load card failed",
			"task_id", util.UUIDToString(task.ID), "issue_id", util.UUIDToString(task.IssueID), "error", err)
		return
	}
	strikes, retryAfter, rerr := recordCardIdleWatchdogStop(ctx, s.Queries, issue, task.AgentID, time.Now())
	if rerr != nil {
		slog.Warn("idle watchdog backoff: record strike failed",
			"task_id", util.UUIDToString(task.ID), "issue_id", util.UUIDToString(task.IssueID), "error", rerr)
		return
	}
	slog.Warn("idle watchdog backoff: recorded fallback-less zero-output stop",
		"task_id", util.UUIDToString(task.ID),
		"issue_id", util.UUIDToString(task.IssueID),
		"agent_id", util.UUIDToString(task.AgentID),
		"tier_id", util.UUIDToString(task.TierID),
		"strikes", strikes,
		"retry_after", retryAfter.UTC().Format(time.RFC3339),
	)
	if strikes < cardIdleWatchdogThreshold {
		return
	}
	updated, uerr := s.Queries.GetIssue(ctx, task.IssueID)
	if uerr != nil {
		updated = issue
	}
	s.escalateCardIdleWatchdogBreaker(ctx, updated, task.AgentID, task.TierID, strikes, retryAfter, failureReason)
}

// escalateCardIdleWatchdogBreaker posts a one-shot escalation comment when a
// non-tiered or fallback-less agent hits cardIdleWatchdogThreshold consecutive
// zero-output idle_watchdog stops.
func (s *TaskService) escalateCardIdleWatchdogBreaker(
	ctx context.Context,
	issue db.Issue,
	agentID pgtype.UUID,
	tierID pgtype.UUID,
	strikes int32,
	retryAfter time.Time,
	failureReason string,
) bool {
	if s == nil || s.Queries == nil || !issue.ID.Valid || !agentID.Valid {
		return false
	}
	if cardTierEscalated(issue, agentID) {
		return false
	}
	reason := strings.TrimSpace(failureReason)
	if reason == "" {
		reason = taskfailure.ReasonIdleWatchdog.String()
	}
	markerVal, err := json.Marshal(reason)
	if err != nil {
		return false
	}
	if _, err := s.Queries.SetIssueMetadataKey(ctx, db.SetIssueMetadataKeyParams{
		ID:          issue.ID,
		WorkspaceID: issue.WorkspaceID,
		Key:         cardTierEscalationKey(agentID),
		Value:       markerVal,
	}); err != nil {
		slog.Warn("idle watchdog breaker: write escalation marker failed",
			"issue_id", util.UUIDToString(issue.ID), "error", err)
		return false
	}

	scopeLabel := "non-tiered"
	if tierID.Valid {
		scopeLabel = "tier `" + util.UUIDToString(tierID) + "` (no healthy fallback)"
		if mt, merr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          tierID,
			WorkspaceID: issue.WorkspaceID,
		}); merr == nil && strings.TrimSpace(mt.Name) != "" {
			scopeLabel = "tier `" + mt.Name + "` (no healthy fallback)"
		}
	}
	arch, hasArch := s.findEscalationArchitect(ctx, issue.WorkspaceID)
	untilStr := retryAfter.UTC().Format(time.RFC3339)
	var msg string
	if hasArch {
		msg = fmt.Sprintf(
			"[@%s](mention://agent/%s) Circuit breaker tripped after %d consecutive zero-output `%s` stops on %s. Backing off automatic retries until `%s` and escalating once for triage.",
			arch.Name, util.UUIDToString(arch.ID), strikes, reason, scopeLabel, untilStr,
		)
	} else {
		msg = fmt.Sprintf(
			"Circuit breaker tripped after %d consecutive zero-output `%s` stops on %s. Backing off automatic retries until `%s`. No architect agent found for mention escalation.",
			strikes, reason, scopeLabel, untilStr,
		)
	}
	var saved db.Comment
	savedOK := s.saveAgentComment(ctx, db.CreateCommentParams{
		ID:       dbid.NewV7(),
		IssueID:  issue.ID,
		AuthorID: agentID,
		Content:  msg,
		Type:     "comment",
	}, func(ctx context.Context, _ db.Issue, params db.CreateCommentParams) (db.CreateCommentRow, error) {
		row, err := s.Queries.CreateComment(ctx, params)
		if err == nil {
			saved = row.Comment()
		}
		return row, err
	})
	if savedOK && hasArch && s.CommentTriggers != nil {
		s.CommentTriggers.DispatchSynthesizedCommentTriggers(ctx, issue, saved)
	}
	slog.Warn("idle watchdog breaker: escalated card after repeated silent stops",
		"issue_id", util.UUIDToString(issue.ID),
		"agent_id", util.UUIDToString(agentID),
		"strikes", strikes,
		"retry_after", untilStr,
		"architect_found", hasArch,
		"comment_saved", savedOK,
	)
	return true
}
