package service

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ProtectedAgent reports whether changing agent's inputs needs a person's own
// action — or a trusted agent run's — because the agent either holds a
// trusted-automation opt-in itself, or implements a Role that does: a Role's
// instructions and skills reach every agent that implements it, so changing
// the Role changes those agents too (M-752 R5).
//
// The handler guards and the wakeup dispatch both read this one predicate, so
// a machine credential cannot reach a trusted agent's prompt through a path
// the other one forgot to check.
func ProtectedAgent(ctx context.Context, q *db.Queries, agent db.Agent) (bool, error) {
	if agent.AllowHumanTriggeredAdmin || agent.AllowCrossWorkspace {
		return true, nil
	}
	if agent.Subtype != "agent" || !agent.ImplementsRoleID.Valid {
		return false, nil
	}
	role, err := q.GetAgent(ctx, agent.ImplementsRoleID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if role.WorkspaceID != agent.WorkspaceID {
		return false, nil
	}
	return role.AllowHumanTriggeredAdmin || role.AllowCrossWorkspace, nil
}
