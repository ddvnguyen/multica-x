package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
)

// v0.15.0 -> v0.15.0 merge M-924 silently dropped these routes and CI stayed
// green because nothing walked the chi router for them. Pin every route
// restored by M-949 (PR #568, merge 998c194) so deleting one fails here.
func TestRestoredV015RoutesAreMounted(t *testing.T) {
	router := NewRouter(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)

	mounted := map[string]bool{}
	err := chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		mounted[method+" "+pattern] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walk router: %v", err)
	}

	want := []string{
		"POST /api/daemon/workspaces/{workspaceId}/github/repo-token",
		"GET /api/me/github/connect",
		"DELETE /api/me/github",
		"GET /api/tasks/{taskId}/usage",
		"POST /api/docs/reorder",
		"POST /api/agents/env/batch",
	}
	for _, route := range want {
		if !mounted[route] {
			t.Errorf("%s is not mounted; M-949 restored it and v0.15.0 regression must fail loudly", route)
		}
	}
}

// Registration alone is not enough: a route moved into the wrong auth group
// (or out of RequireWorkspaceMember) still shows up in chi.Walk. Probe the
// router through ServeHTTP with a nil pool to assert each restored route sits
// under the auth group M-949 restored it to.
func TestRestoredV015RoutesSitUnderExpectedAuthGroups(t *testing.T) {
	router := NewRouter(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)

	errorText := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var body struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
		}
		return body.Error
	}
	do := func(method, path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	// Unauthenticated probes: the daemon group answers "missing authorization
	// header"; the user/member Auth group answers "missing authorization".
	unauthCases := []struct {
		method string
		path   string
		want   string
	}{
		{http.MethodPost, "/api/daemon/workspaces/0190a2b4-0000-7000-8000-000000000010/github/repo-token", "missing authorization header"},
		{http.MethodGet, "/api/me/github/connect", "missing authorization"},
		{http.MethodDelete, "/api/me/github", "missing authorization"},
		{http.MethodGet, "/api/tasks/0190a2b4-0000-7000-8000-000000000002/usage", "missing authorization"},
		{http.MethodPost, "/api/docs/reorder", "missing authorization"},
		{http.MethodPost, "/api/agents/env/batch", "missing authorization"},
	}
	for _, tc := range unauthCases {
		rec := do(tc.method, tc.path, "")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated status = %d, want 401 (body %q)", tc.method, tc.path, rec.Code, rec.Body.String())
			continue
		}
		if got := errorText(t, rec); got != tc.want {
			t.Errorf("%s %s unauthenticated error = %q, want %q; route is in the wrong auth group", tc.method, tc.path, got, tc.want)
		}
	}

	// Signed JWT without a workspace selector: the three RequireWorkspaceMember
	// routes must pass Auth and then reject with the workspace-selection 400.
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"sub":   "0190a2b4-0000-7000-8000-000000000001",
		"email": "restored-routes@example.test",
		"exp":   time.Now().Add(time.Hour).Unix(),
	}).SignedString(auth.JWTSecret())
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	memberCases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/tasks/0190a2b4-0000-7000-8000-000000000002/usage"},
		{http.MethodPost, "/api/docs/reorder"},
		{http.MethodPost, "/api/agents/env/batch"},
	}
	for _, tc := range memberCases {
		rec := do(tc.method, tc.path, token)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s authenticated-without-workspace status = %d, want 400 (body %q)", tc.method, tc.path, rec.Code, rec.Body.String())
			continue
		}
		if got := errorText(t, rec); !strings.Contains(got, "workspace_id or workspace_slug is required") {
			t.Errorf("%s %s authenticated-without-workspace error = %q, want workspace selection error; route is not under RequireWorkspaceMember", tc.method, tc.path, got)
		}
	}
}
