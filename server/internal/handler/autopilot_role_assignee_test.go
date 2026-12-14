package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

// M-928 review follow-up: autopilot save-time admission must resolve a
// flag-enabled Role the same way AgentReadiness (dispatch) does. A Role is
// model-free, so "no runtime bound" is its normal shape; requiring one froze
// every Role-assigned autopilot out of create/reactivate — including the
// Leader hourly deep checkup row that migration 864 could only patch in SQL.

func createRoleAutopilot(t *testing.T, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("POST", "/api/autopilots?workspace_id="+testWorkspaceID, body)
	testHandler.CreateAutopilot(w, req)
	return w
}

func TestCreateAutopilot_RoleAssignee_FlagGate(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	roleID := roleForReadinessTest(t)
	body := map[string]any{
		"title":          "role assigned autopilot",
		"assignee_id":    roleID,
		"execution_mode": "run_only",
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)
	blocked := createRoleAutopilot(t, body)
	if blocked.Code != http.StatusUnprocessableEntity || !strings.Contains(blocked.Body.String(), "needs a runtime") {
		t.Fatalf("flag-off Role autopilot create = %d: %s, want 422 runtime requirement", blocked.Code, blocked.Body.String())
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)
	allowed := createRoleAutopilot(t, body)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("flag-on Role autopilot create = %d: %s, want 201", allowed.Code, allowed.Body.String())
	}
	var ap AutopilotResponse
	if err := json.NewDecoder(allowed.Body).Decode(&ap); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM autopilot WHERE id = $1`, ap.ID)
	})
	if ap.Status != "active" || ap.AssigneeID != roleID {
		t.Fatalf("created autopilot = (%q, %q), want (active, %s)", ap.Status, ap.AssigneeID, roleID)
	}
}

func TestUpdateAutopilot_ReactivateRoleAssignee(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	roleID := roleForReadinessTest(t)
	// Start on a runtime-bound agent so the paused row is legal under either
	// flag; the reactivation is what has to resolve the Role.
	agentID := createWebhookTestAgent(t, "RoleReactivate Agent")
	apID := createWebhookTestAutopilot(t, agentID, "paused", "run_only")

	reactivate := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := newRequest("PATCH", "/api/autopilots/"+apID+"?workspace_id="+testWorkspaceID, map[string]any{
			"assignee_id": roleID,
			"status":      "active",
		})
		req = withURLParam(req, "id", apID)
		testHandler.UpdateAutopilot(w, req)
		return w
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)
	blocked := reactivate()
	if blocked.Code != http.StatusUnprocessableEntity || !strings.Contains(blocked.Body.String(), "needs a runtime") {
		t.Fatalf("flag-off Role autopilot reactivate = %d: %s, want 422 runtime requirement", blocked.Code, blocked.Body.String())
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)
	allowed := reactivate()
	if allowed.Code != http.StatusOK {
		t.Fatalf("flag-on Role autopilot reactivate = %d: %s, want 200", allowed.Code, allowed.Body.String())
	}
	var status, assignee string
	if err := testPool.QueryRow(context.Background(),
		`SELECT status, assignee_id FROM autopilot WHERE id = $1`, apID).Scan(&status, &assignee); err != nil {
		t.Fatalf("read autopilot: %v", err)
	}
	if status != "active" || assignee != roleID {
		t.Fatalf("reactivated autopilot = (%q, %q), want (active, %s)", status, assignee, roleID)
	}
}

func TestCreateAutopilot_SquadRoleLeader_FlagGate(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	roleID := roleForReadinessTest(t)

	var squadID string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO squad (workspace_id, name, description, leader_id, creator_id)
		VALUES ($1, 'AP Role Leader Squad', '', $2, $3)
		RETURNING id
	`, testWorkspaceID, roleID, testUserID).Scan(&squadID); err != nil {
		t.Fatalf("create squad: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM squad WHERE id = $1`, squadID)
	})

	body := map[string]any{
		"title":          "role-led squad autopilot",
		"assignee_type":  "squad",
		"assignee_id":    squadID,
		"execution_mode": "run_only",
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)
	blocked := createRoleAutopilot(t, body)
	if blocked.Code != http.StatusUnprocessableEntity || !strings.Contains(blocked.Body.String(), "squad leader needs a runtime") {
		t.Fatalf("flag-off Role-led squad autopilot create = %d: %s, want 422 squad leader runtime requirement", blocked.Code, blocked.Body.String())
	}

	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)
	allowed := createRoleAutopilot(t, body)
	if allowed.Code != http.StatusCreated {
		t.Fatalf("flag-on Role-led squad autopilot create = %d: %s, want 201", allowed.Code, allowed.Body.String())
	}
	var ap AutopilotResponse
	if err := json.NewDecoder(allowed.Body).Decode(&ap); err != nil {
		t.Fatalf("decode: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM autopilot WHERE id = $1`, ap.ID)
	})
}
