package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ErrWakeupCreatorNotAllowed is returned when a non-Owner, non-Orchestrator
// caller tries to create an issue_wakeup. M-1208 L0 guard.
var ErrWakeupCreatorNotAllowed = errors.New("worker agents cannot call issue_wakeup create; use the wake_orchestrator tool (or 'multica wake orchestrator') so waits are batched through Orchestrator")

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
