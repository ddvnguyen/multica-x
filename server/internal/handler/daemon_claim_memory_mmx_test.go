package handler

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestMmxClaimAgentRoleStamping(t *testing.T) {
	t.Run("prefers agent.Role over TierRole and composition.RoleName", func(t *testing.T) {
		resp := AgentTaskResponse{Agent: &TaskAgentData{ID: "a1", Name: "Alpha"}}
		mmxApplyClaimAgentRole(resp.Agent, db.Agent{
			Role:     pgtype.Text{String: "architect", Valid: true},
			TierRole: pgtype.Text{String: "engineer", Valid: true},
		})
		applyClaimMemoryScopeMMX(&resp, db.Workspace{}, service.RoleComposition{
			RoleID:   pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
			RoleName: "orchestrator",
		})
		if got := resp.Agent.CustomEnv[mmxClaimAgentRoleEnv]; got != "architect" {
			t.Fatalf("CustomEnv[%s] = %q, want %q", mmxClaimAgentRoleEnv, got, "architect")
		}
	})

	t.Run("falls back to TierRole when Role is empty", func(t *testing.T) {
		resp := AgentTaskResponse{Agent: &TaskAgentData{ID: "a2", Name: "Beta"}}
		mmxApplyClaimAgentRole(resp.Agent, db.Agent{
			TierRole: pgtype.Text{String: "orchestrator", Valid: true},
		})
		if got := resp.Agent.CustomEnv[mmxClaimAgentRoleEnv]; got != "orchestrator" {
			t.Fatalf("CustomEnv[%s] = %q, want %q", mmxClaimAgentRoleEnv, got, "orchestrator")
		}
	})

	t.Run("falls back to composition.RoleName when agent roles are empty", func(t *testing.T) {
		resp := AgentTaskResponse{Agent: &TaskAgentData{ID: "a3", Name: "Gamma"}}
		mmxApplyClaimAgentRole(resp.Agent, db.Agent{})
		applyClaimMemoryScopeMMX(&resp, db.Workspace{}, service.RoleComposition{
			RoleID:   pgtype.UUID{Bytes: [16]byte{2}, Valid: true},
			RoleName: "Architect",
		})
		if got := resp.Agent.CustomEnv[mmxClaimAgentRoleEnv]; got != "Architect" {
			t.Fatalf("CustomEnv[%s] = %q, want %q", mmxClaimAgentRoleEnv, got, "Architect")
		}
	})
}
