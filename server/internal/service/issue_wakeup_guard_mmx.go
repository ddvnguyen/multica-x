package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ErrWakeupCreatorNotAllowed is returned when a non-Owner, non-Orchestrator
// caller tries to create an issue_wakeup. M-1208 L0 guard.
var ErrWakeupCreatorNotAllowed = errors.New("worker agents cannot call issue_wakeup create; use the wake_orchestrator tool (or 'multica wake orchestrator') so waits are batched through Orchestrator")


// isWorkspaceOrchestrator reports whether agentID is the workspace Orchestrator.
func (s *IssueWakeupService) isWorkspaceOrchestrator(ctx context.Context, q *db.Queries, ws, agentID pgtype.UUID) bool {
	if !agentID.Valid {
		return false
	}
	agent, err := q.GetAgentInWorkspace(ctx, db.GetAgentInWorkspaceParams{ID: agentID, WorkspaceID: ws})
	if err != nil {
		return false
	}
	// Prefer explicit config row.
	if tx, err := s.Tasks.TxStarter.Begin(ctx); err == nil {
		defer tx.Rollback(ctx)
		var cfgAgent pgtype.UUID
		row := tx.QueryRow(ctx, "SELECT orchestrator_agent_id FROM mmx_orchestrator_config WHERE workspace_id=$1", ws)
		if err := row.Scan(&cfgAgent); err == nil && cfgAgent.Valid {
			return cfgAgent == agentID
		}
	}
	// Fallback: named Orchestrator with human-triggered admin.
	if agent.Name == "Orchestrator" && agent.AllowHumanTriggeredAdmin {
		return true
	}
	return false
}

// mmxWakeupCreatorAllowed enforces the M-1208 L0 guard. It returns nil when
// the caller is permitted. When feature flag is off, it is a no-op.
func (s *IssueWakeupService) mmxWakeupCreatorAllowed(ctx context.Context, q *db.Queries, ws, member pgtype.UUID, source pgtype.UUID) error {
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
		if err != nil || m.Role != "owner" {
			return ErrWakeupCreatorNotAllowed
		}
		return nil
	}
	// Agent task source.
	task, err := q.GetAgentTask(ctx, source)
	if err != nil {
		return ErrWakeupCreatorNotAllowed
	}
	if s.isWorkspaceOrchestrator(ctx, q, ws, task.AgentID) {
		return nil
	}
	return ErrWakeupCreatorNotAllowed
}
