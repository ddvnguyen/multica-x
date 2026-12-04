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
