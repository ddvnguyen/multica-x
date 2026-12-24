package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// A cloud token carries no run to judge, so it is refused on the trusted-agent
// routes and on the opt-ins alike. Neither decision needs the database.
func TestTrustedAgentGuardRefusesCloudToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPatch, "/api/workspaces/x", nil)
	req.Header.Set("X-Actor-Source", "cloud_pat")

	w := httptest.NewRecorder()
	(&Handler{}).AllowTrustedHumanTriggeredAgent(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler ran for a cloud token")
	})).ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("guard status = %d, want 403", w.Code)
	}

	w = httptest.NewRecorder()
	if (&Handler{}).requireTrustedAutomationOwner(w, req, "member", "x") || w.Code != http.StatusForbidden {
		t.Fatalf("opt-in change admitted for a cloud token (status %d)", w.Code)
	}
}

const adminScopeTestWorkspace = "11111111-1111-1111-1111-111111111111"

// An admin-scoped mag_ token (minted by the workspace owner, M-1145) is the one
// machine credential the trusted-agent config routes admit. The auth middleware
// stamps X-Actor-Source/Sope from the token row; the wrapper admits it and marks
// the request admitted so the handler's own protected-target guards yield.
func TestTrustedAgentGuardAdmitsAdminScopedAgentToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPatch, "/api/workspaces/"+adminScopeTestWorkspace, nil)
	req.Header.Set("X-Actor-Source", "agent_token")
	req.Header.Set("X-Actor-Scope", "admin")
	req.Header.Set("X-Workspace-ID", adminScopeTestWorkspace)
	req.Header.Set("X-Agent-ID", "22222222-2222-2222-2222-222222222222")

	ran := false
	w := httptest.NewRecorder()
	(&Handler{}).AllowTrustedHumanTriggeredAgent(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran = true
		if !isTrustedAgentRequest(r) {
			t.Error("admin-scoped token was not marked admitted")
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)
	if !ran || w.Code != http.StatusOK {
		t.Fatalf("admin-scoped agent token not admitted: ran=%v status=%d", ran, w.Code)
	}
	// A route that calls the direct guard (no wrapper middleware) passes too.
	w = httptest.NewRecorder()
	if (&Handler{}).requireTrustedAgentWrite(w, req, mustUUID(t, adminScopeTestWorkspace)) {
		t.Fatalf("direct protected-write guard refused an admin-scoped token (status %d)", w.Code)
	}
}

func TestTrustedAgentGuardRefusesWorkerAgentToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPatch, "/api/workspaces/"+adminScopeTestWorkspace, nil)
	req.Header.Set("X-Actor-Source", "agent_token") // no X-Actor-Scope: ordinary worker token
	req.Header.Set("X-Workspace-ID", adminScopeTestWorkspace)
	w := httptest.NewRecorder()
	(&Handler{}).AllowTrustedHumanTriggeredAgent(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("handler ran for an ordinary agent token")
	})).ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("guard status = %d, want 403", w.Code)
	}
	w = httptest.NewRecorder()
	if !(&Handler{}).requireTrustedAgentWrite(w, req, mustUUID(t, adminScopeTestWorkspace)) || w.Code != http.StatusForbidden {
		t.Fatalf("direct protected-write guard admitted an ordinary agent token (status %d)", w.Code)
	}
}

// Admin scope reaches the config routes only: RequireHumanActor routes (token
// minting, members, billing, ...) still refuse it like every machine credential.
func TestRequireHumanActorRefusesAdminScopedAgentToken(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/agents/x/tokens", nil)
	req.Header.Set("X-Actor-Source", "agent_token")
	req.Header.Set("X-Actor-Scope", "admin")
	w := httptest.NewRecorder()
	RequireHumanActor(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("human-only handler ran for an admin-scoped agent token")
	})).ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("RequireHumanActor status = %d, want 403", w.Code)
	}
}
