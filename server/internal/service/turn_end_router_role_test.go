package service

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// M-928: Roles are runtimeless by design — the run resolves a tier at enqueue —
// so the turn-end router must treat a flag-enabled Role as available, and
// runtime teardown must never pause a Role-assigned autopilot for
// agent_runtime_required.
func TestTurnEndRouterRoleReadiness(t *testing.T) {
	ctx := context.Background()
	f, svc, issue, _ := continueFixture(t, "in_progress")
	dbIssue := mustGetIssue(t, f, issue)
	roleID := f.Agent(t, "role no runtime", "", testutil.Cols{"subtype": "role", "tier_role": "engineer"})

	svc.FeatureFlags = roleFlagService(true, f.WorkspaceID)
	if got, err := isAssignedRouterAgentAvailable(ctx, f.q, dbIssue, parseTestUUID(t, roleID), svc.FeatureFlags); err != nil || got != "available" {
		t.Fatalf("flag-on Role availability = %q/%v, want available", got, err)
	}

	// A Role seated as lead resolves through selection too.
	f.Exec(t, `UPDATE issue SET metadata=jsonb_set(metadata,'{quota_seats}',jsonb_build_object('lead',jsonb_build_array($1::uuid),'architect','[]'::jsonb)) WHERE workspace_id=$2 AND number=86`,
		roleID, f.WorkspaceID)
	selected, availability, err := selectTurnEndRouterAgent(ctx, f.q, dbIssue, "leader", svc.FeatureFlags)
	if err != nil || availability != "available" || util.UUIDToString(selected.ID) != roleID {
		t.Fatalf("select leader = %v/%q/%v, want the Role available", selected.ID, availability, err)
	}

	svc.FeatureFlags = roleFlagService(false, f.WorkspaceID)
	if got, err := isAssignedRouterAgentAvailable(ctx, f.q, dbIssue, parseTestUUID(t, roleID), svc.FeatureFlags); err != nil || got != "agent_unavailable" {
		t.Fatalf("flag-off Role availability = %q/%v, want agent_unavailable", got, err)
	}
}

func TestTeardownRuntimeNeverPausesRoleAutopilots(t *testing.T) {
	ctx := context.Background()
	f, owner := newPrincipalFixture(t)
	runtime := f.Runtime(t, "doomed runtime", testutil.Cols{"owner_id": owner})
	agent := f.Agent(t, "bound agent", runtime, testutil.Cols{"owner_id": owner})
	// A legacy-bound Role: it carries a runtime_id row the teardown unbinds,
	// but the binding was never its route to execution.
	role := f.Agent(t, "legacy-bound role", runtime, testutil.Cols{"owner_id": owner, "subtype": "role", "tier_role": "engineer"})

	autopilot := func(assignee string) string {
		t.Helper()
		return f.Insert(t, "autopilot", testutil.Cols{
			"workspace_id":    f.WorkspaceID,
			"title":           "teardown probe " + assignee,
			"assignee_type":   "agent",
			"assignee_id":     assignee,
			"status":          "active",
			"execution_mode":  "run_only",
			"created_by_type": "member",
			"created_by_id":   f.UserID,
		})
	}
	agentAP := autopilot(agent)
	roleAP := autopilot(role)

	if _, err := TeardownRuntime(ctx, f.q, parseTestUUID(t, runtime), RuntimeTeardownOptions{}); err != nil {
		t.Fatalf("TeardownRuntime: %v", err)
	}
	paused := func(id string) (string, string) {
		t.Helper()
		var status, reason string
		f.QueryRow(t, `SELECT status, COALESCE(pause_reason,'') FROM autopilot WHERE id=$1`, id).Scan(&status, &reason)
		return status, reason
	}
	if status, reason := paused(agentAP); status != "paused" || reason != "agent_runtime_required" {
		t.Fatalf("agent autopilot = %q/%q, want paused/agent_runtime_required", status, reason)
	}
	if status, reason := paused(roleAP); status != "active" || reason != "" {
		t.Fatalf("role autopilot = %q/%q, want active with no pause reason", status, reason)
	}
}
