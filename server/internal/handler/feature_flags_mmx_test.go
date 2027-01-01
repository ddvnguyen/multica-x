package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

const (
	testAdminWorkspaceID = "00000000-0000-0000-0000-000000000099"
	testOtherWorkspaceID = "00000000-0000-0000-0000-000000000088"
)

func newTestMMXFlagHandler() *Handler {
	svc, _ := featureflags.WrapServiceWithMmxOverrides(featureflag.NewService(featureflag.NewStaticProvider()))
	return &Handler{FeatureFlags: svc}
}

func reqWithWorkspaceAndRole(method, target string, body []byte, workspaceID, role, actorSource string) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if actorSource != "" {
		req.Header.Set("X-Actor-Source", actorSource)
	}
	ctx := middleware.SetMemberContext(req.Context(), workspaceID, db.Member{Role: role})
	req.Header.Set("X-User-ID", "00000000-0000-0000-0000-000000000001")
	return req.WithContext(ctx)
}

func reqWithMemberRole(method, target string, body []byte, role, actorSource string) *http.Request {
	return reqWithWorkspaceAndRole(method, target, body, testAdminWorkspaceID, role, actorSource)
}

func TestMMXFeatureFlagsOwnerCanToggleAndUpdatesPublicConfig(t *testing.T) {
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", testAdminWorkspaceID)
	h := newTestMMXFlagHandler()
	r := chi.NewRouter()
	h.RegisterMMXFeatureFlagRoutes(r)

	// Initial list shows all 10 flags ON and can_edit=true for owner.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, reqWithMemberRole(http.MethodGet, "/mmx/feature-flags", nil, "owner", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /mmx/feature-flags = %d: %s", w.Code, w.Body.String())
	}
	var list mmxFeatureFlagsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Flags) != 10 {
		t.Fatalf("expected 10 flags, got %d", len(list.Flags))
	}
	if !list.CanEdit {
		t.Fatal("expected can_edit=true for owner")
	}

	// Owner toggles mmx_threads OFF.
	body := []byte(`{"enabled":false}`)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, reqWithMemberRole(http.MethodPut, "/mmx/feature-flags/mmx_threads", body, "owner", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT /mmx/feature-flags/mmx_threads = %d: %s", w.Code, w.Body.String())
	}
	var updated featureflags.MmxFlagState
	if err := json.Unmarshal(w.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated: %v", err)
	}
	if updated.EffectiveEnabled || updated.Source != "db_override" {
		t.Fatalf("expected effective=false db_override, got %+v", updated)
	}

	// Frontend /api/config immediately reflects the OFF state.
	cw := httptest.NewRecorder()
	h.GetConfig(cw, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	if cw.Code != http.StatusOK {
		t.Fatalf("GetConfig = %d: %s", cw.Code, cw.Body.String())
	}
	var cfg AppConfig
	if err := json.Unmarshal(cw.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if cfg.FeatureFlags[featureflags.MmxThreads] {
		t.Fatal("expected /api/config feature_flags.mmx_threads to be false immediately after toggle")
	}

	// Clearing override (enabled: null) restores default ON.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, reqWithMemberRole(http.MethodPut, "/mmx/feature-flags/mmx_threads", []byte(`{"enabled":null}`), "owner", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("PUT clear = %d: %s", w.Code, w.Body.String())
	}
	if !featureflags.MmxThreadsEnabled(context.Background(), h.FeatureFlags) {
		t.Fatal("expected mmx_threads ON after clearing override")
	}
}

func TestMMXFeatureFlagsForbiddenForNonOwnerAndAgentTokens(t *testing.T) {
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", testAdminWorkspaceID)
	h := newTestMMXFlagHandler()
	r := chi.NewRouter()
	h.RegisterMMXFeatureFlagRoutes(r)

	cases := []struct {
		name        string
		role        string
		actorSource string
	}{
		{"member", "member", ""},
		{"admin", "admin", ""},
		{"owner_with_agent_token", "owner", "agent_token"},
		{"owner_with_task_token", "owner", "task_token"},
		{"owner_with_mcp_token", "owner", "mcp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, reqWithMemberRole(http.MethodPut, "/mmx/feature-flags/mmx_threads", []byte(`{"enabled":false}`), tc.role, tc.actorSource))
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s: expected 403, got %d: %s", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestMMXFeatureFlagsAdminWorkspaceGateFallbackAndOverride(t *testing.T) {
	h := newTestMMXFlagHandler()
	r := chi.NewRouter()
	h.RegisterMMXFeatureFlagRoutes(r)

	// Unset MMX_FLAG_ADMIN_WORKSPACE_ID falls back to defaultMMXFlagAdminWorkspaceID.
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", "")
	for _, tc := range []struct {
		method, path string
		body         []byte
	}{
		{http.MethodPut, "/mmx/feature-flags/mmx_threads", []byte(`{"enabled":false}`)},
		{http.MethodGet, "/mmx/releases/status", nil},
		{http.MethodGet, "/mmx/releases/queue", nil},
	} {
		// Default admin workspace owner is allowed.
		w := httptest.NewRecorder()
		r.ServeHTTP(w, reqWithWorkspaceAndRole(tc.method, tc.path, tc.body, defaultMMXFlagAdminWorkspaceID, "owner", ""))
		if w.Code != http.StatusOK {
			t.Fatalf("fallback admin ws %s %s: expected 200, got %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		// Any other workspace owner gets 403.
		w = httptest.NewRecorder()
		r.ServeHTTP(w, reqWithWorkspaceAndRole(tc.method, tc.path, tc.body, testOtherWorkspaceID, "owner", ""))
		if w.Code != http.StatusForbidden {
			t.Fatalf("fallback other ws %s %s: expected 403, got %d", tc.method, tc.path, w.Code)
		}
	}

	// Explicit MMX_FLAG_ADMIN_WORKSPACE_ID overrides the default.
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", testAdminWorkspaceID)
	for _, tc := range []struct {
		method, path string
		body         []byte
	}{
		{http.MethodPut, "/mmx/feature-flags/mmx_threads", []byte(`{"enabled":false}`)},
		{http.MethodGet, "/mmx/releases/status", nil},
		{http.MethodGet, "/mmx/releases/queue", nil},
	} {
		// Override workspace owner is allowed.
		w := httptest.NewRecorder()
		r.ServeHTTP(w, reqWithWorkspaceAndRole(tc.method, tc.path, tc.body, testAdminWorkspaceID, "owner", ""))
		if w.Code != http.StatusOK {
			t.Fatalf("override admin ws %s %s: expected 200, got %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
		// Default workspace owner gets 403 once overridden.
		w = httptest.NewRecorder()
		r.ServeHTTP(w, reqWithWorkspaceAndRole(tc.method, tc.path, tc.body, defaultMMXFlagAdminWorkspaceID, "owner", ""))
		if w.Code != http.StatusForbidden {
			t.Fatalf("override default ws %s %s: expected 403, got %d", tc.method, tc.path, w.Code)
		}
		// Unrelated workspace owner still gets 403.
		w = httptest.NewRecorder()
		r.ServeHTTP(w, reqWithWorkspaceAndRole(tc.method, tc.path, tc.body, testOtherWorkspaceID, "owner", ""))
		if w.Code != http.StatusForbidden {
			t.Fatalf("override other ws %s %s: expected 403, got %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestMMXFeatureFlagsUnknownKeyReturns404(t *testing.T) {
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", testAdminWorkspaceID)
	h := newTestMMXFlagHandler()
	r := chi.NewRouter()
	h.RegisterMMXFeatureFlagRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, reqWithMemberRole(http.MethodPut, "/mmx/feature-flags/not_a_flag", []byte(`{"enabled":false}`), "owner", ""))
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMMXReleaseStatusAndHealthProbe(t *testing.T) {
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"v0.17.4-test","commit":"abc1234"}`))
	}))
	defer probe.Close()

	SetMMXBuildInfo("v0.17.4-local", "deadbeef")
	t.Setenv("MMX_FLAG_ADMIN_WORKSPACE_ID", testAdminWorkspaceID)
	t.Setenv("MMX_ENV_LABEL", "dsh-z")
	t.Setenv("MMX_LANE_HEALTH_URL", probe.URL)
	t.Setenv("MMX_PROD_HEALTH_URL", "")

	h := newTestMMXFlagHandler()
	r := chi.NewRouter()
	h.RegisterMMXFeatureFlagRoutes(r)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, reqWithMemberRole(http.MethodGet, "/mmx/releases/status", nil, "owner", ""))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /mmx/releases/status = %d: %s", w.Code, w.Body.String())
	}
	var resp mmxReleaseStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode release status: %v", err)
	}
	if resp.CurrentEnv != "dsh-z" || resp.Version != "v0.17.4-local" || resp.Commit != "deadbeef" {
		t.Fatalf("unexpected build info: %+v", resp)
	}
	if len(resp.Targets) != 2 || !resp.Targets[0].Reachable || resp.Targets[0].Commit != "abc1234" {
		t.Fatalf("unexpected targets: %+v", resp.Targets)
	}
	if resp.Targets[1].Configured {
		t.Fatalf("expected unconfigured prod target: %+v", resp.Targets[1])
	}
}
