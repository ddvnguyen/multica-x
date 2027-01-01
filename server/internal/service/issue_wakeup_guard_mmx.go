package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/eventcontract"
)

// ErrWakeupCreatorNotAllowed is returned when a non-Owner, non-Orchestrator
// caller tries to create an issue_wakeup. M-1208 L0 guard.
var ErrWakeupCreatorNotAllowed = errors.New("worker agents cannot call issue_wakeup create; use the wake_orchestrator tool (or 'multica wake orchestrator') so waits are batched through Orchestrator")

// ErrWakeupTargetNotOrchestrator is returned when mmx_orchestrator_wake is on
// and an issue_wakeup create/update/enable targets a non-Orchestrator agent.
// M-1208 / M-1313: enforced on the save path only so dispatch does not
// permanently disable existing worker rules.
var ErrWakeupTargetNotOrchestrator = fmt.Errorf("%w: issue_wakeup can only target the workspace Orchestrator while mmx_orchestrator_wake is enabled; use the wake_orchestrator tool (or 'multica wake orchestrator') so waits are batched through Orchestrator", ErrWakeupAgentNotInvocable)

// isWorkspaceOrchestrator reports whether agentID is the workspace Orchestrator.
// Queries run through the caller's db.DBTX (tx inside IssueWakeupService.save)
// and fail closed on any query error other than pgx.ErrNoRows.
func isWorkspaceOrchestrator(ctx context.Context, dbtx db.DBTX, q *db.Queries, ws, agentID pgtype.UUID) (bool, error) {
	if !agentID.Valid {
		return false, nil
	}
	// Prefer explicit config row.
	var cfgAgent pgtype.UUID
	err := dbtx.QueryRow(ctx, "SELECT orchestrator_agent_id FROM mmx_orchestrator_config WHERE workspace_id=$1", ws).Scan(&cfgAgent)
	if err == nil {
		return cfgAgent.Valid && cfgAgent == agentID, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	// Fallback: single named Orchestrator with human-triggered admin.
	agent, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: agentID, WorkspaceID: ws})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return agent.Name == "Orchestrator" && agent.AllowHumanTriggeredAdmin && !agent.ArchivedAt.Valid, nil
}

// mmxWakeupCreatorAllowed enforces the M-1208 L0 guard. It returns nil when
// the caller is permitted. When feature flag is off, it is a no-op.
func (s *IssueWakeupService) mmxWakeupCreatorAllowed(ctx context.Context, tx pgx.Tx, q *db.Queries, ws, member, source pgtype.UUID) error {
	if !featureflags.MmxOrchestratorWakeEnabled(ctx, s.Tasks.FeatureFlags) {
		return nil
	}
	// Human request: allow only workspace owner.
	if !source.Valid {
		if !member.Valid {
			return ErrWakeupCreatorNotAllowed
		}
		m, err := q.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
			UserID:      member,
			WorkspaceID: ws,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWakeupCreatorNotAllowed
			}
			return err
		}
		if m.Role != "owner" {
			return ErrWakeupCreatorNotAllowed
		}
		return nil
	}
	// Agent task source.
	task, err := q.GetAgentTask(ctx, source)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrWakeupCreatorNotAllowed
		}
		return err
	}
	ok, err := isWorkspaceOrchestrator(ctx, tx, q, ws, task.AgentID)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return ErrWakeupCreatorNotAllowed
}

// wakeupTargetAllowed reports whether an agent may be the target of an
// issue_wakeup. Architect role agents (tier_role="architect") and agents
// implementing such a role (e.g. Claude Arc) are never woken this way.
func wakeupTargetAllowed(ctx context.Context, q *db.Queries, agent db.Agent) bool {
	if agent.TierRole.Valid && agent.TierRole.String == "architect" {
		return false
	}
	if agent.ImplementsRoleID.Valid && q != nil {
		role, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{
			ID:          agent.ImplementsRoleID,
			WorkspaceID: agent.WorkspaceID,
		})
		if err == nil && role.TierRole.Valid && role.TierRole.String == "architect" {
			return false
		}
	}
	return true
}

// wakeupTierStamp holds the tier-resolution stamp for a Role wakeup run (M-681).
type wakeupTierStamp struct {
	runtimeID         pgtype.UUID
	modelOverride     pgtype.Text
	thinkingLevel     pgtype.Text
	serviceTier       pgtype.Text
	tierID            pgtype.UUID
	memberID          pgtype.UUID
	parked            pgtype.Bool
	tierExplicit      pgtype.Bool
	qualityFallback   pgtype.Bool
	qualityUnverified pgtype.Bool
	// M-1014: the wakeup continues the previous turn on this Role tier, so
	// it carries the same warm-resume stamp the mention/assign path writes.
	isWarmResume  bool
	warmWaitUntil pgtype.Timestamptz
}

func (s *IssueWakeupService) wakeupTierStampForAgent(ctx context.Context, agent db.Agent, issue db.Issue, requester pgtype.UUID, threadCommentID pgtype.UUID) (wakeupTierStamp, bool, error) {
	var none wakeupTierStamp
	if !roleRunEnabled(ctx, s.Tasks, agent) {
		return none, false, nil
	}
	res, parked, queuedOnly, err := s.Tasks.applyRoleTierResolution(ctx, agent, agent.WorkspaceID, issue.ID, issue.Properties, TierTriggerOverride{Requester: requester, ThreadCommentID: threadCommentID})
	if err != nil {
		return none, false, err
	}
	if queuedOnly {
		return wakeupTierStamp{parked: parked}, true, nil
	}
	return wakeupTierStamp{
		runtimeID:         res.runtimeID,
		modelOverride:     res.modelOverride,
		thinkingLevel:     res.thinkingLevel,
		serviceTier:       res.serviceTier,
		tierID:            res.tierID,
		memberID:          res.memberID,
		qualityFallback:   pgtype.Bool{Bool: res.qualityFallback, Valid: res.qualityFallback},
		qualityUnverified: pgtype.Bool{Bool: res.qualityUnverified, Valid: res.qualityUnverified},
		isWarmResume:      res.isWarmResume,
		warmWaitUntil:     res.warmWaitUntil,
	}, false, nil
}

// mmxDeferWakeupAtSave pushes an at/after wakeup fire time past the target
// agent's active provider quota wall (M-989).
func mmxDeferWakeupAtSave(ctx context.Context, tx pgx.Tx, kind string, agentID pgtype.UUID, now time.Time, next pgtype.Timestamptz) pgtype.Timestamptz {
	if kind != "at" || !next.Valid {
		return next
	}
	if wall, blocked := agentLatestQuotaWall(ctx, tx, agentID, now); blocked {
		resume := wall.Add(providerQuotaDeferMargin)
		if resume.After(next.Time) {
			return pgtype.Timestamptz{Time: resume, Valid: true}
		}
	}
	return next
}

// mmxWakeupTargetAllowed enforces the M-1313 Orchestrator-only target guard on
// the save path. When mmx_orchestrator_wake is off, it is a no-op.
func (s *IssueWakeupService) mmxWakeupTargetAllowed(ctx context.Context, dbtx db.DBTX, q *db.Queries, ws, agentID pgtype.UUID) error {
	if !featureflags.MmxOrchestratorWakeEnabled(ctx, s.Tasks.FeatureFlags) {
		return nil
	}
	ok, err := isWorkspaceOrchestrator(ctx, dbtx, q, ws, agentID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrWakeupTargetNotOrchestrator
	}
	return nil
}

// mmxCheckWakeupSave runs the target, creator (M-1208), Orchestrator-only
// target (M-1313), authorization, and quota-defer (M-989) checks for
// IssueWakeupService.save.
func (s *IssueWakeupService) mmxCheckWakeupSave(ctx context.Context, tx pgx.Tx, q *db.Queries, workspace, issueWS, member, source pgtype.UUID, agent db.Agent, kind string, now time.Time, next pgtype.Timestamptz) (pgtype.Timestamptz, error) {
	if !wakeupTargetAllowed(ctx, q, agent) {
		return next, ErrWakeupTargetNotAllowed
	}
	if err := s.mmxWakeupCreatorAllowed(ctx, tx, q, workspace, member, source); err != nil {
		return next, err
	}
	if err := s.mmxWakeupTargetAllowed(ctx, tx, q, workspace, agent.ID); err != nil {
		return next, err
	}
	if err := s.authorize(ctx, q, issueWS, member, agent); err != nil {
		return next, err
	}
	return mmxDeferWakeupAtSave(ctx, tx, kind, agent.ID, now, next), nil
}

// mmxDeferWakeupAtDispatch defers a wakeup run past the target agent's active
// provider quota wall (M-989). Returns true when the wakeup was deferred.
func mmxDeferWakeupAtDispatch(ctx context.Context, tx pgx.Tx, q *db.Queries, w db.IssueWakeup, agentID pgtype.UUID, now time.Time) (bool, error) {
	if !agentID.Valid {
		return false, nil
	}
	wall, blocked := agentLatestQuotaWall(ctx, tx, agentID, now)
	if !blocked {
		return false, nil
	}
	var hasPendingInput bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM issue_wakeup_receipt WHERE wakeup_id=$1 AND revision=$2 AND processed_at IS NULL)", w.ID, w.Revision).Scan(&hasPendingInput); err != nil {
		return false, err
	}
	timeDue := (w.Kind != "event" || len(w.Condition) > 0) && w.NextFireAt.Valid && !w.NextFireAt.Time.After(now)
	if !hasPendingInput && !timeDue {
		return false, nil
	}
	resume := wall.Add(providerQuotaDeferMargin)
	msg := pgtype.Text{String: "Wakeup deferred: target quota resets at " + wall.UTC().Format(time.RFC3339), Valid: true}
	if err := q.AdvanceIssueWakeup(ctx, db.AdvanceIssueWakeupParams{ID: w.ID, Enabled: w.Enabled, NextFireAt: pgtype.Timestamptz{Time: resume, Valid: true}, LastError: msg}); err != nil {
		return false, err
	}
	return true, nil
}

// mmxCoalesceRapidFailureWake checks whether a failure-evidence wake should be
// folded into a recent non-wakeup run for the same (issue, agent) (M-989).
func mmxCoalesceRapidFailureWake(
	ctx context.Context, tx pgx.Tx, q *db.Queries, issueID pgtype.UUID,
	w db.IssueWakeup, now time.Time, receipts []db.IssueWakeupReceipt,
	ids []pgtype.UUID, taskExists, manual, enabled bool, next pgtype.Timestamptz, timedOut bool,
	markTimedOut func() error, note func(string, map[string]any) error,
) (bool, error) {
	if taskExists || manual {
		return false, nil
	}
	activeID, _, nonWakeup, ok := recentActiveIssueTask(ctx, tx, issueID, w.AgentID, now)
	if !ok || !nonWakeup {
		return false, nil
	}
	failureEvidence := false
	for _, r := range receipts {
		if r.EventType == eventcontract.EventTaskFailed {
			failureEvidence = true
			break
		}
	}
	if !failureEvidence {
		return false, nil
	}
	if err := q.ConsumeWakeupReceipts(ctx, db.ConsumeWakeupReceiptsParams{Ids: ids}); err != nil {
		return false, err
	}
	if err := q.AdvanceIssueWakeup(ctx, db.AdvanceIssueWakeupParams{ID: w.ID, Enabled: enabled, NextFireAt: next}); err != nil {
		return false, err
	}
	if timedOut {
		if err := markTimedOut(); err != nil {
			return false, err
		}
	}
	details := wakeupTriggerDetails(db.AgentTaskQueue{}, receipts)
	details["outcome"] = wakeupOutcomeMerged
	details["task_id"] = util.UUIDToString(activeID)
	if err := note(wakeupActivityTriggered, details); err != nil {
		return false, err
	}
	return true, nil
}
