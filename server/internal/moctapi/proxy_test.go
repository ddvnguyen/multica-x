package moctapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAllowlistedRoutesForwardScopedRequests(t *testing.T) {
	tests := []struct {
		name, method, path, body, upstreamPath string
	}{
		{"list", "GET", "/team/v1/memory?limit=8", "", "/team/v1/memory"},
		{"create", "POST", "/team/v1/memory", `{"type":"rule","title":"t","body":"b","attrs":{"level":"must"}}`, "/team/v1/memory"},
		{"get", "POST", "/team/v1/memory/get", `{"ids":["mem_1"]}`, "/team/v1/memory/mem_1"},
		{"usage", "GET", "/team/v1/memory/usage", "", "/team/v1/memory/usage"},
		{"versions", "GET", "/team/v1/memory/mem_1/versions", "", "/team/v1/memory/mem_1/versions"},
		{"approve", "POST", "/team/v1/memory/mem_1/approve", `{"baseVersion":2}`, "/team/v1/memory/mem_1/approve"},
		{"retract", "POST", "/team/v1/memory/mem_1/retract", `{"baseVersion":2}`, "/team/v1/memory/mem_1/retract"},
		{"purge", "POST", "/team/v1/memory/mem_1/purge", `{}`, "/team/v1/memory/mem_1/purge"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotPath := ""
			gotAuth := map[string]string{}
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth[r.URL.Path] = r.Header.Get("Authorization")
				// M-546: single-record routes are scoped by workspace — the
				// relay carries the same scope the lookup gate just proved.
				if strings.HasPrefix(r.URL.Path, "/team/v1/memory/mem_") {
					if got := r.URL.Query().Get("workspaceId"); got != "multica:ws:ws-a" {
						t.Errorf("%s workspace scope = %q, want multica:ws:ws-a", r.URL.Path, got)
					}
				}
				if r.URL.Path == "/team/v1/memory/get" {
					t.Errorf("proxy must not call POST /team/v1/memory/get; got %s %s", r.Method, r.URL.Path)
				}
				if r.URL.Path == "/team/v1/memory/mem_1" && r.Method == http.MethodGet {
					if r.URL.Query().Get("workspaceId") != "multica:ws:ws-a" {
						t.Errorf("workspace scope = %q", r.URL.Query().Get("workspaceId"))
					}
					if tc.name == "get" && r.URL.Query().Get("expertId") != "multica:user:user-a" {
						t.Errorf("actor scope = %q", r.URL.Query().Get("expertId"))
					}
					_, _ = io.WriteString(w, `{"id":"mem_1","workspaceId":"multica:ws:ws-a"}`)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer backend.Close()
			proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
			req := httptest.NewRequest(tc.method, "http://app.test"+tc.path, strings.NewReader(tc.body))
			if tc.method == "POST" {
				req.Header.Set("Content-Type", "application/json")
			}
			res := httptest.NewRecorder()
			proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true}, strings.SplitN(tc.path, "?", 2)[0])
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d body %s", res.Code, res.Body.String())
			}
			if gotPath != tc.upstreamPath {
				t.Fatalf("upstream path = %q, want %q", gotPath, tc.upstreamPath)
			}
			// M-1167: only human write relays carry the bearer; every read
			// path (list, get, usage, versions) and the lookup stay open and
			// send no credential.
			wantAuth := ""
			switch tc.name {
			case "create", "approve", "retract", "purge":
				wantAuth = "Bearer " + testHumanToken
			}
			if tc.name == "create" {
				if gotAuth["/team/v1/memory"] != wantAuth {
					t.Errorf("create Authorization = %q, want %q", gotAuth["/team/v1/memory"], wantAuth)
				}
			} else if tc.name == "get" {
				if gotAuth["/team/v1/memory/mem_1"] != wantAuth {
					t.Errorf("get Authorization = %q, want none", gotAuth["/team/v1/memory/mem_1"])
				}
			} else {
				if gotAuth[tc.upstreamPath] != wantAuth {
					t.Errorf("%s Authorization = %q, want %q", tc.name, gotAuth[tc.upstreamPath], wantAuth)
				}
				if tc.name == "approve" || tc.name == "retract" || tc.name == "purge" {
					if gotAuth["/team/v1/memory/mem_1"] != "" {
						t.Errorf("%s lookup carried Authorization %q, want none", tc.name, gotAuth["/team/v1/memory/mem_1"])
					}
				}
			}
		})
	}
}

func TestStatusIsHostAuthoredAndDoesNotExposeBackendDetails(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team/v1/health" {
			t.Fatalf("health path = %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"ok":true,"schema":8,"dbPath":"/private/path"}`)
	}))
	defer backend.Close()
	req := httptest.NewRequest("GET", "http://app.test/status", nil)
	res := httptest.NewRecorder()
	New(backend.URL).Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a"}, "/status")
	var body map[string]any
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &body) != nil {
		t.Fatalf("status/body = %d %s", res.Code, res.Body.String())
	}
	if body["ok"] != true || body["schema"] != float64(8) || body["reachable"] != true || strings.Contains(res.Body.String(), "dbPath") {
		t.Fatalf("status response = %s", res.Body.String())
	}
}

func TestApproveRequiresAdminAndRejectsForeignWorkspaceRecord(t *testing.T) {
	for _, tc := range []struct {
		name            string
		admin           bool
		recordWorkspace string
		want            int
	}{
		{"member denied", false, "multica:ws:ws-a", http.StatusForbidden},
		{"foreign workspace hidden", true, "multica:ws:ws-b", http.StatusNotFound},
		{"admin allowed", true, "multica:ws:ws-a", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/team/v1/memory/mem_1" && r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"id":"mem_1","workspaceId":"`+tc.recordWorkspace+`"}`)
					return
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer backend.Close()
			req := httptest.NewRequest("POST", "http://app.test/team/v1/memory/mem_1/approve", strings.NewReader(`{"baseVersion":1}`))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken}).Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: tc.admin}, "/team/v1/memory/mem_1/approve")
			if res.Code != tc.want {
				t.Fatalf("status = %d body %s, want %d", res.Code, res.Body.String(), tc.want)
			}
		})
	}
}

// M-570: create-note and purge are owner/admin-only additions to the closed
// allow-list. The proxy authors actor + workspace scope server-side; purge
// additionally re-checks the record's workspace through a lookup.
func TestCreateNoteNeedsAdminAndAuthorsScope(t *testing.T) {
	var gotBody map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team/v1/memory" || r.Method != http.MethodPost {
			t.Errorf("upstream = %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		if r.URL.Query().Get("workspaceId") != "multica:ws:ws-a" {
			t.Errorf("workspace scope = %q", r.URL.Query().Get("workspaceId"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"record":{"id":"mem_9","status":"active"}}`)
	}))
	defer backend.Close()
	proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
	request := func(admin bool, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://app.test/team/v1/memory", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: admin}, "/team/v1/memory")
		return res
	}
	if res := request(false, `{"type":"decision","title":"t","body":"b"}`); res.Code != http.StatusForbidden {
		t.Fatalf("member create status = %d body %s, want 403", res.Code, res.Body.String())
	}
	for _, tc := range []struct{ name, body string }{
		{"missing title", `{"type":"decision","body":"b"}`},
		{"bad type", `{"type":"task","title":"t","body":"b"}`},
		{"foreign team home", `{"type":"decision","title":"t","body":"b","homeKind":"team","homeRef":"multica:ws:other"}`},
		{"decision needs issue home", `{"type":"decision","title":"t","body":"b","homeKind":"team","homeRef":"multica:ws:ws-a"}`},
		{"decision needs attrs", `{"type":"decision","title":"t","body":"b","homeKind":"task","homeRef":"multica:issue:22222222-2222-4222-8222-222222222222"}`},
		{"rule needs level", `{"type":"rule","title":"t","body":"b","homeKind":"team","homeRef":"multica:ws:ws-a"}`},
		{"how_to_work not in workspace", `{"type":"how_to_work","title":"t","body":"b","homeKind":"team","homeRef":"multica:ws:ws-a"}`},
	} {
		if res := request(true, tc.body); res.Code != http.StatusBadRequest && res.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d body %s, want 4xx", tc.name, res.Code, res.Body.String())
		}
	}
	// A rule on the workspace with its level is the allowed shape: the proxy
	// defaults an empty home to the team home, and authors actor + scope.
	res := request(true, `{"type":"rule","title":"t","body":"b","attrs":{"level":"must"}}`)
	if res.Code != http.StatusOK {
		t.Fatalf("admin create status = %d body %s", res.Code, res.Body.String())
	}
	actor, _ := gotBody["actor"].(map[string]any)
	if gotBody["workspaceId"] != "multica:ws:ws-a" || actor["kind"] != "human" || actor["id"] != "multica:user:user-a" {
		t.Fatalf("server-authored scope = %v", gotBody)
	}
	home, _ := gotBody["home"].(map[string]any)
	if home["kind"] != "team" || home["ref"] != "multica:ws:ws-a" {
		t.Fatalf("default home = %v", home)
	}
	attrs, _ := gotBody["attrs"].(map[string]any)
	if attrs["level"] != "must" {
		t.Fatalf("attrs = %v, want level must", gotBody["attrs"])
	}
}

func TestPurgeNeedsAdminAndOwnWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name            string
		admin           bool
		recordWorkspace string
		want            int
	}{
		{"member denied", false, "multica:ws:ws-a", http.StatusForbidden},
		{"foreign workspace hidden", true, "multica:ws:ws-b", http.StatusNotFound},
		{"admin allowed", true, "multica:ws:ws-a", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotActor map[string]any
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/team/v1/memory/mem_1" && r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"id":"mem_1","workspaceId":"`+tc.recordWorkspace+`"}`)
					return
				}
				if r.URL.Path != "/team/v1/memory/mem_1/purge" || r.Method != http.MethodPost {
					t.Errorf("upstream = %s %s", r.Method, r.URL.Path)
				}
				var payload struct {
					Actor map[string]any `json:"actor"`
				}
				_ = json.NewDecoder(r.Body).Decode(&payload)
				gotActor = payload.Actor
				_, _ = io.WriteString(w, `{"id":"mem_1","status":"purged"}`)
			}))
			defer backend.Close()
			req := httptest.NewRequest("POST", "http://app.test/team/v1/memory/mem_1/purge", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken}).Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: tc.admin}, "/team/v1/memory/mem_1/purge")
			if res.Code != tc.want {
				t.Fatalf("status = %d body %s, want %d", res.Code, res.Body.String(), tc.want)
			}
			if tc.want == http.StatusOK && (gotActor["kind"] != "human" || gotActor["id"] != "multica:user:user-a") {
				t.Fatalf("purge actor = %v, want the human caller", gotActor)
			}
		})
	}
}

func TestMoctSecretEnvelopeRelaysByteForByte(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"ok":false,"code":"SECRET_DETECTED","error":"content looks like a credential"}`)
	}))
	defer backend.Close()
	proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
	// A rule on the team home with its level is the allowed shape that reaches
	// moct-be: the proxy validates the home, then relays the backend's answer.
	body := `{"type":"rule","title":"t","body":"b","homeKind":"team","homeRef":"multica:ws:ws-a","attrs":{"level":"must"}}`
	req := httptest.NewRequest("POST", "http://app.test/team/v1/memory", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true}, "/team/v1/memory")
	if res.Code != http.StatusUnprocessableEntity {
		t.Fatalf("secret status = %d body %s, want 422", res.Code, res.Body.String())
	}
	var errorBody map[string]any
	if json.Unmarshal(res.Body.Bytes(), &errorBody) != nil || errorBody["code"] != "SECRET_DETECTED" {
		t.Fatalf("secret body = %s", res.Body.String())
	}
}

func TestMoctErrorsHaveStableShapeAndAllowlistIsClosed(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"ok":false,"code":"bad","error":"invalid"}`)
	}))
	defer backend.Close()
	proxy := New(backend.URL)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://app.test"+path, strings.NewReader(body))
		if method == "POST" {
			req.Header.Set("Content-Type", "application/json")
		}
		res := httptest.NewRecorder()
		proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true}, path)
		return res
	}
	bad := request("GET", "/team/v1/memory/mem_1/restore", "")
	if bad.Code != http.StatusNotFound {
		t.Fatalf("closed allowlist status = %d", bad.Code)
	}
	var errorBody map[string]any
	if json.Unmarshal(bad.Body.Bytes(), &errorBody) != nil || errorBody["ok"] != false || errorBody["error"] != "not found" {
		t.Fatalf("error body = %s", bad.Body.String())
	}
	relayed := request("GET", "/team/v1/memory", "")
	if relayed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("upstream status = %d", relayed.Code)
	}
}

func TestListIgnoresCallerWorkspaceAndBoundsLimit(t *testing.T) {
	var got url.Values
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.URL.Query(); _, _ = io.WriteString(w, `{}`) }))
	defer backend.Close()
	req := httptest.NewRequest("GET", "http://app.test/team/v1/memory?workspaceId=other&expertId=other&limit=999", nil)
	res := httptest.NewRecorder()
	New(backend.URL).Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a"}, "/team/v1/memory")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", res.Code, res.Body.String())
	}
	if got.Get("workspaceId") != "multica:ws:ws-a" || got.Get("expertId") != "multica:user:user-a" || got.Get("limit") != "20" {
		t.Fatalf("forwarded query = %v", got)
	}
}

// M-542: null-workspace expert-home records are Role knowledge containment.
// A home expert that is a Role HERE owns the knowledge here (visible);
// a home expert that lives nowhere this workspace can see stays hidden.
// Every other shape keeps the legacy allowance.
func TestVersionsContainsNullWorkspaceRoleKnowledge(t *testing.T) {
	const (
		roleHereID   = "55555555-5555-4555-8555-555555555555"
		agentHereID  = "66666666-6666-4666-8666-666666666666"
		foreignID    = "77777777-7777-4777-8777-777777777777"
		versionsPath = "/team/v1/memory/mem_r/versions"
	)
	for _, tc := range []struct {
		name     string
		record   string
		wantCode int
	}{
		{"role in this workspace visible", `{"id":"mem_r","home":{"kind":"expert","ref":"multica:agent:` + roleHereID + `"}}`, http.StatusOK},
		{"agent in this workspace keeps legacy", `{"id":"mem_r","home":{"kind":"expert","ref":"multica:agent:` + agentHereID + `"}}`, http.StatusOK},
		{"expert from another workspace hidden", `{"id":"mem_r","home":{"kind":"expert","ref":"multica:agent:` + foreignID + `"}}`, http.StatusNotFound},
		{"team home keeps legacy", `{"id":"mem_r","home":{"kind":"team","ref":"multica:ws:ws-a"}}`, http.StatusOK},
		{"workspace-set record still exact-matched", `{"id":"mem_r","workspaceId":"multica:ws:ws-a","home":{"kind":"expert","ref":"multica:agent:` + roleHereID + `"}}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/team/v1/memory/mem_r" && r.Method == http.MethodGet {
					_, _ = io.WriteString(w, tc.record)
					return
				}
				_, _ = io.WriteString(w, `{"versions":[]}`)
			}))
			defer backend.Close()
			identity := Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true}
			identity.AgentInWorkspace = func(_ context.Context, id string) (bool, error) {
				return id == roleHereID || id == agentHereID, nil
			}
			identity.RoleInWorkspace = func(_ context.Context, id string) (bool, error) {
				return id == roleHereID, nil
			}
			req := httptest.NewRequest("GET", "http://app.test"+versionsPath, nil)
			res := httptest.NewRecorder()
			New(backend.URL).Serve(res, req, identity, versionsPath)
			if res.Code != tc.wantCode {
				t.Fatalf("status = %d body %s, want %d", res.Code, res.Body.String(), tc.wantCode)
			}
		})
	}
}

func TestPresenceHeartbeatRoute(t *testing.T) {
	tests := []struct {
		name, body string
		wantCode   int
	}{
		{
			name:     "valid body with isOwner true stamps server-side fields",
			body:     `{"clientId":"claude-desktop","surface":"web"}`,
			wantCode: http.StatusOK,
		},
		{
			name:     "missing clientId returns 400",
			body:     `{"surface":"web"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "empty clientId returns 400",
			body:     `{"clientId":"","surface":"web"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "clientId over 100 chars returns 400",
			body:     `{"clientId":"` + strings.Repeat("a", 101) + `","surface":"web"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "missing surface returns 400",
			body:     `{"clientId":"desktop"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "surface over 50 chars returns 400",
			body:     `{"clientId":"desktop","surface":"` + strings.Repeat("s", 51) + `"}`,
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "non-JSON body returns 400",
			body:     `not-json`,
			wantCode: http.StatusBadRequest,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath, gotMethod string
			var gotBody map[string]any
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotMethod = r.Method
				data, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(data, &gotBody)
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer backend.Close()
			proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
			req := httptest.NewRequest("POST", "http://app.test/team/v1/presence/heartbeat",
				strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			proxy.Serve(res, req,
				Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true, IsOwner: true},
				"/team/v1/presence/heartbeat")
			if res.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d; body=%s", res.Code, tc.wantCode, res.Body.String())
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			if gotPath != "/team/v1/presence/heartbeat" {
				t.Errorf("upstream path = %q", gotPath)
			}
			if gotMethod != "POST" {
				t.Errorf("upstream method = %q, want POST", gotMethod)
			}
			// Verify server-side stamping.
			if ws, _ := gotBody["workspaceId"].(string); ws != "multica:ws:ws-a" {
				t.Errorf("workspaceId = %q, want multica:ws:ws-a", ws)
			}
			if ar, _ := gotBody["actorRef"].(string); ar != "multica:user:user-a" {
				t.Errorf("actorRef = %q, want multica:user:user-a", ar)
			}
			if isOwner, _ := gotBody["isOwner"].(bool); !isOwner {
				t.Error("isOwner = false, want true (identity.IsOwner was true)")
			}
			if cid, _ := gotBody["clientId"].(string); cid != "claude-desktop" && tc.name == "valid body with isOwner true stamps server-side fields" {
				t.Errorf("clientId = %q, want claude-desktop", cid)
			}
			if surf, _ := gotBody["surface"].(string); surf != "web" && tc.name == "valid body with isOwner true stamps server-side fields" {
				t.Errorf("surface = %q, want web", surf)
			}
		})
	}
}

// M-822: the web app reaches this proxy through a Next.js rewrite, so the
// browser Origin (public frontend host) never matches r.Host (rewrite target).
// The origin gate must accept an exact match against the configured frontend
// origins in addition to the classic same-host case, and must keep rejecting
// subdomain/suffix lookalikes.
func TestOriginGate(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer backend.Close()
	tests := []struct {
		name     string
		origin   string
		host     string
		allowed  []string
		wantCode int
	}{
		{"same host allowed", "http://app.test", "app.test", nil, http.StatusOK},
		{"same host case-insensitive", "http://APP.test", "app.test", nil, http.StatusOK},
		{"configured frontend origin allowed", "https://multica.ddvnguyen.com", "192.168.7.99:3702", []string{"https://multica.ddvnguyen.com"}, http.StatusOK},
		{"configured origin with path prefix allowed", "https://multica.ddvnguyen.com/app", "backend.internal", []string{"https://multica.ddvnguyen.com/"}, http.StatusOK},
		{"configured origin case-insensitive host", "https://MULTICA.ddvnguyen.com", "backend.internal", []string{"https://multica.ddvnguyen.com"}, http.StatusOK},
		{"unconfigured origin rejected", "https://evil.example", "app.test", []string{"https://multica.ddvnguyen.com"}, http.StatusForbidden},
		{"subdomain of configured origin rejected", "https://evil.multica.ddvnguyen.com", "backend.internal", []string{"https://multica.ddvnguyen.com"}, http.StatusForbidden},
		{"suffix lookalike rejected", "https://multica.ddvnguyen.com.evil.example", "backend.internal", []string{"https://multica.ddvnguyen.com"}, http.StatusForbidden},
		{"empty origin header passes through", "", "app.test", nil, http.StatusOK},
		{"unparseable origin rejected", "not a url", "app.test", nil, http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxy := New(backend.URL).WithAllowedOrigins(tc.allowed)
			req := httptest.NewRequest("GET", "http://"+tc.host+"/status", nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			req.Host = tc.host
			res := httptest.NewRecorder()
			proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a"}, "/status")
			if res.Code != tc.wantCode {
				t.Fatalf("status = %d body %s, want %d", res.Code, res.Body.String(), tc.wantCode)
			}
		})
	}
}

func TestWithAllowedOriginsNormalizesAndDeduplicates(t *testing.T) {
	proxy := New("http://backend.internal").WithAllowedOrigins([]string{
		" https://Multica.Ddvnguyen.com ",
		"https://multica.ddvnguyen.com/",
		"",
		"   ",
	})
	if len(proxy.allowedOrigins) != 1 {
		t.Fatalf("allowedOrigins = %v, want one normalized entry", proxy.allowedOrigins)
	}
	if !strings.EqualFold(proxy.allowedOrigins[0], "multica.ddvnguyen.com") {
		t.Fatalf("allowedOrigins[0] = %q, want multica.ddvnguyen.com", proxy.allowedOrigins[0])
	}
}

func TestPresenceGetRoute(t *testing.T) {
	var gotPath, gotMethod string
	var gotQuery url.Values
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotMethod = r.Method
		gotQuery = r.URL.Query()
		_, _ = io.WriteString(w, `{"state":"online","since":"2026-01-01T00:00:00Z","last_beat_at":"2026-01-01T00:01:00Z","surfaces":["web"]}`)
	}))
	defer backend.Close()
	proxy := New(backend.URL)
	req := httptest.NewRequest("GET", "http://app.test/team/v1/presence", nil)
	res := httptest.NewRecorder()
	proxy.Serve(res, req,
		Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true, IsOwner: true},
		"/team/v1/presence")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", res.Code, res.Body.String())
	}
	if gotPath != "/team/v1/presence" {
		t.Errorf("upstream path = %q", gotPath)
	}
	if gotMethod != "GET" {
		t.Errorf("upstream method = %q, want GET", gotMethod)
	}
	if ws := gotQuery.Get("workspaceId"); ws != "multica:ws:ws-a" {
		t.Errorf("workspaceId query = %q, want multica:ws:ws-a", ws)
	}
}

const testHumanToken = "human-token-0123456789abcdef0123456789"

// M-1167: an admin whose human credential is not provisioned gets a host 403
// and no upstream call at all — no lookup, no relay, no existence oracle.
func TestUnprovisionedMemberRefusedWithoutUpstreamCall(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"create", "POST", "/team/v1/memory", `{"type":"rule","title":"t","body":"b","attrs":{"level":"must"}}`},
		{"approve", "POST", "/team/v1/memory/mem_1/approve", `{"baseVersion":1}`},
		{"retract", "POST", "/team/v1/memory/mem_1/retract", `{"baseVersion":1}`},
		{"purge", "POST", "/team/v1/memory/mem_1/purge", `{}`},
		{"heartbeat", "POST", "/team/v1/presence/heartbeat", `{"clientId":"c","surface":"web"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstreamCalls := 0
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls++
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer backend.Close()
			// Another member's token is provisioned; user-a's is not.
			proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:someone-else": testHumanToken})
			req := httptest.NewRequest(tc.method, "http://app.test"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true, IsOwner: true}, tc.path)
			if res.Code != http.StatusForbidden {
				t.Fatalf("status = %d body %s, want 403", res.Code, res.Body.String())
			}
			if !strings.Contains(res.Body.String(), "MOCT human credential is not provisioned for this member") {
				t.Fatalf("body = %s", res.Body.String())
			}
			if upstreamCalls != 0 {
				t.Fatalf("upstream calls = %d, want 0", upstreamCalls)
			}
		})
	}
}

// M-1167: a machine credential never receives a human token, even when the
// caller's member ref is provisioned — approve and retract included (M-570
// only covered create/purge/heartbeat).
func TestMachineIdentityNeverGetsHumanToken(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"create", "POST", "/team/v1/memory", `{"type":"rule","title":"t","body":"b","attrs":{"level":"must"}}`},
		{"approve", "POST", "/team/v1/memory/mem_1/approve", `{"baseVersion":1}`},
		{"retract", "POST", "/team/v1/memory/mem_1/retract", `{"baseVersion":1}`},
		{"purge", "POST", "/team/v1/memory/mem_1/purge", `{}`},
		{"heartbeat", "POST", "/team/v1/presence/heartbeat", `{"clientId":"c","surface":"web"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstreamCalls := 0
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls++
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer backend.Close()
			proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
			req := httptest.NewRequest(tc.method, "http://app.test"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true, IsOwner: true, Machine: true}, tc.path)
			if res.Code != http.StatusForbidden {
				t.Fatalf("status = %d body %s, want 403", res.Code, res.Body.String())
			}
			if upstreamCalls != 0 {
				t.Fatalf("upstream calls = %d, want 0", upstreamCalls)
			}
		})
	}
}

// M-1167: the machine gate must not close read paths. A Machine identity
// still reaches list/get/usage/versions/presence_get/status, and none of those
// upstream requests carries an Authorization header.
func TestMachineIdentityReadsStayOpenWithoutCredential(t *testing.T) {
	for _, tc := range []struct {
		name, method, path, body string
	}{
		{"list", "GET", "/team/v1/memory", ""},
		{"get", "POST", "/team/v1/memory/get", `{"ids":["mem_1"]}`},
		{"usage", "GET", "/team/v1/memory/usage", ""},
		{"versions", "GET", "/team/v1/memory/mem_1/versions", ""},
		{"presence", "GET", "/team/v1/presence", ""},
		{"status", "GET", "/status", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sawAuth bool
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					sawAuth = true
				}
				switch r.URL.Path {
				case "/team/v1/memory/mem_1":
					_, _ = io.WriteString(w, `{"id":"mem_1","workspaceId":"multica:ws:ws-a"}`)
				case "/team/v1/memory/get":
					t.Errorf("proxy must not call POST /team/v1/memory/get")
				case "/team/v1/health":
					_, _ = io.WriteString(w, `{"ok":true,"schema":9}`)
				default:
					_, _ = io.WriteString(w, `{"ok":true}`)
				}
			}))
			defer backend.Close()
			proxy := New(backend.URL).WithHumanTokens(map[string]string{"multica:user:user-a": testHumanToken})
			req := httptest.NewRequest(tc.method, "http://app.test"+tc.path, strings.NewReader(tc.body))
			if tc.method == "POST" {
				req.Header.Set("Content-Type", "application/json")
			}
			res := httptest.NewRecorder()
			proxy.Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a", Admin: true, Machine: true}, tc.path)
			if res.Code != http.StatusOK {
				t.Fatalf("status = %d body %s, want 200", res.Code, res.Body.String())
			}
			if sawAuth {
				t.Fatal("a read path sent an Authorization header")
			}
		})
	}
}

func TestLookupRecordsTreatsMismatchedIDAsMissing(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/team/v1/memory/mem_1":
			_, _ = io.WriteString(w, `{"id":"mem_1","workspaceId":"multica:ws:ws-a"}`)
		case "/team/v1/memory/usage":
			// Static GET route payload has no matching record id.
			_, _ = io.WriteString(w, `{"byHome":[],"total":5}`)
		case "/team/v1/memory/inject":
			// Static GET route payload has a different id.
			_, _ = io.WriteString(w, `{"id":"other_id","entries":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"ok":false,"code":"NOT_FOUND"}`)
		}
	}))
	defer backend.Close()
	req := httptest.NewRequest(http.MethodPost, "http://app.test/team/v1/memory/get", strings.NewReader(`{"ids":["mem_1","usage","inject"]}`))
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	New(backend.URL).Serve(res, req, Identity{WorkspaceID: "ws-a", ActorID: "user-a"}, "/team/v1/memory/get")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d body %s, want 200", res.Code, res.Body.String())
	}
	var out struct {
		Records []struct {
			ID string `json:"id"`
		} `json:"records"`
		Missing []string `json:"missing"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v body=%s", err, res.Body.String())
	}
	if len(out.Records) != 1 || out.Records[0].ID != "mem_1" {
		t.Fatalf("records = %+v, want only mem_1", out.Records)
	}
	if len(out.Missing) != 2 || out.Missing[0] != "usage" || out.Missing[1] != "inject" {
		t.Fatalf("missing = %v, want [usage inject]", out.Missing)
	}
}
