package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestTaskMemoryReportRequiresIssueReadAccess(t *testing.T) {
	workspaceID := dbfx.Workspace(t, "Private report", "private-report-"+uuid.NewString())
	issueID := dbfx.Issue(t, "Unreadable run", testutil.Cols{"workspace_id": workspaceID})
	req := testutil.WithHeaders(httptest.NewRequest(http.MethodGet, "/", nil),
		"X-User-ID", testUserID, "X-Workspace-ID", workspaceID)
	route := chi.NewRouteContext()
	route.URLParams.Add("id", issueID)
	route.URLParams.Add("taskId", uuid.NewString())
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, route))
	recorder := httptest.NewRecorder()
	inboxWorkspaceHandler(testHandler.GetTaskMemoryReport).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unreadable issue memory report status=%d body=%s, want 404", recorder.Code, recorder.Body.String())
	}
}

func TestMemoryReportPart(t *testing.T) {
	tests := []struct {
		name, result string
		wantNote     string
		wantBody     string
		wantNull     bool
	}{
		{name: "memory reason is returned", result: `{"init_context":{"parts":[{"part":"instructions"},{"part":"memory","tokens":0,"note":"MOCT seam is off"}]}}`, wantNote: "MOCT seam is off"},
		{name: "injected entries are returned", result: `{"init_context":{"parts":[{"part":"memory","entries":[{"id":"r1","type":"rule","title":"Keep it clear","body":"Use plain language."}]}]}}`, wantBody: "Use plain language."},
		{name: "missing report", result: `{}`, wantNull: true},
		{name: "malformed report", result: `not json`, wantNull: true},
		{name: "report without memory", result: `{"init_context":{"parts":[{"part":"task"}]}}`, wantNull: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := memoryReportPart(json.RawMessage(tc.result))
			if tc.wantNull {
				if string(got) != "null" {
					t.Fatalf("memory = %s, want null", got)
				}
				return
			}
			var part map[string]any
			if err := json.Unmarshal(got, &part); err != nil {
				t.Fatalf("decode memory part: %v", err)
			}
			if tc.wantNote != "" && part["note"] != tc.wantNote {
				t.Fatalf("note = %v, want %q", part["note"], tc.wantNote)
			}
			if tc.wantBody != "" {
				entries, ok := part["entries"].([]any)
				if !ok || len(entries) != 1 {
					t.Fatalf("entries = %v, want body %q", part["entries"], tc.wantBody)
				}
				entry, ok := entries[0].(map[string]any)
				if !ok || entry["body"] != tc.wantBody {
					t.Fatalf("entry = %v, want body %q", entries[0], tc.wantBody)
				}
			}
		})
	}
}

// M-570: the human-only purge gate must match exactly the route the proxy
// serves, or agents keep a delete path (too narrow) or humans lose it (too
// wide).
func TestIsMoctPurgeRequest(t *testing.T) {
	ws := "11111111-1111-4111-8111-111111111111"
	purge := "/api/workspaces/" + ws + "/moct/team/v1/memory/mem_1/purge"
	for _, tc := range []struct {
		name, method, path string
		want               bool
	}{
		{"purge matches", http.MethodPost, purge, true},
		{"approve is not purge", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory/mem_1/approve", false},
		{"bad id is not purge", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory/mem%201/purge", false},
		{"get purge is not purge", http.MethodGet, purge, false},
		{"purge without id is not purge", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory/purge", false},
		{"list is not purge", http.MethodGet, "/api/workspaces/" + ws + "/moct/team/v1/memory", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if got := isMoctPurgeRequest(req); got != tc.want {
				t.Fatalf("isMoctPurgeRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// M-570: agent task tokens bind X-User-ID to the runtime owner's user, so
// create-note needs the same machine-credential gate as purge — otherwise an
// agent files human-authored notes that skip the approval gate.
func TestIsMoctCreateRequest(t *testing.T) {
	ws := "11111111-1111-4111-8111-111111111111"
	collection := "/api/workspaces/" + ws + "/moct/team/v1/memory"
	for _, tc := range []struct {
		name, method, path string
		want               bool
	}{
		{"create matches", http.MethodPost, collection, true},
		{"get list is not create", http.MethodGet, collection, false},
		{"get subpath is not create", http.MethodPost, collection + "/get", false},
		{"purge is not create", http.MethodPost, collection + "/mem_1/purge", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if got := isMoctCreateRequest(req); got != tc.want {
				t.Fatalf("isMoctCreateRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// M-831: owner presence heartbeats need the same machine-credential gate as
// memory writes — otherwise an agent token could spoof owner presence.
func TestIsMoctHeartbeatRequest(t *testing.T) {
	ws := "11111111-1111-4111-8111-111111111111"
	heartbeat := "/api/workspaces/" + ws + "/moct/team/v1/presence/heartbeat"
	for _, tc := range []struct {
		name, method, path string
		want               bool
	}{
		{"heartbeat matches", http.MethodPost, heartbeat, true},
		{"get presence is not heartbeat", http.MethodGet, heartbeat, false},
		{"get list presence is not heartbeat", http.MethodGet, "/api/workspaces/" + ws + "/moct/team/v1/presence", false},
		{"memory create is not heartbeat", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if got := isMoctHeartbeatRequest(req); got != tc.want {
				t.Fatalf("isMoctHeartbeatRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// M-1167: approve and retract are human write routes now, so the machine
// credential gate must recognise them exactly like the proxy's own matcher.
func TestIsMoctApproveAndRetractRequests(t *testing.T) {
	ws := "11111111-1111-4111-8111-111111111111"
	base := "/api/workspaces/" + ws + "/moct/team/v1/memory/mem_1"
	for _, tc := range []struct {
		name, method, path string
		approve, retract   bool
	}{
		{"approve matches", http.MethodPost, base + "/approve", true, false},
		{"retract matches", http.MethodPost, base + "/retract", false, true},
		{"get approve is not approve", http.MethodGet, base + "/approve", false, false},
		{"get retract is not retract", http.MethodGet, base + "/retract", false, false},
		{"purge is neither", http.MethodPost, base + "/purge", false, false},
		{"create is neither", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory", false, false},
		{"bad id is not approve", http.MethodPost, "/api/workspaces/" + ws + "/moct/team/v1/memory/mem%201/approve", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if got := isMoctApproveRequest(req); got != tc.approve {
				t.Fatalf("isMoctApproveRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.approve)
			}
			if got := isMoctRetractRequest(req); got != tc.retract {
				t.Fatalf("isMoctRetractRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.retract)
			}
		})
	}
}

// M-1167: the combined gate covers all five human write routes and none of
// the open read routes (POST /memory/get included).
func TestIsMoctHumanWriteRequest(t *testing.T) {
	ws := "11111111-1111-4111-8111-111111111111"
	base := "/api/workspaces/" + ws + "/moct/team/v1"
	for _, tc := range []struct {
		name, method, path string
		want               bool
	}{
		{"create", http.MethodPost, base + "/memory", true},
		{"approve", http.MethodPost, base + "/memory/mem_1/approve", true},
		{"retract", http.MethodPost, base + "/memory/mem_1/retract", true},
		{"purge", http.MethodPost, base + "/memory/mem_1/purge", true},
		{"heartbeat", http.MethodPost, base + "/presence/heartbeat", true},
		{"list read", http.MethodGet, base + "/memory", false},
		{"get read", http.MethodPost, base + "/memory/get", false},
		{"usage read", http.MethodGet, base + "/memory/usage", false},
		{"versions read", http.MethodGet, base + "/memory/mem_1/versions", false},
		{"presence read", http.MethodGet, base + "/presence", false},
		{"status", http.MethodGet, base + "/status", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, nil)
			if got := isMoctHumanWriteRequest(req); got != tc.want {
				t.Fatalf("isMoctHumanWriteRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

// M-1167: the human credential registry fails closed and never logs secrets.
func TestParseMoctHumanTokens(t *testing.T) {
	const (
		userA = "multica:user:11111111-1111-4111-8111-111111111111"
		token = "human-token-0123456789abcdef0123456789"
	)
	valid := `{"` + userA + `":"` + token + `"}`
	got := parseMoctHumanTokens(valid)
	if len(got) != 1 || got[userA] != token {
		t.Fatalf("parsed = %v", got)
	}
	if len(parseMoctHumanTokens("")) != 0 || len(parseMoctHumanTokens("not json")) != 0 || len(parseMoctHumanTokens("[]")) != 0 {
		t.Fatal("malformed registry must fail closed")
	}
	mixed := `{"` + userA + `":"` + token + `","multica:user:not-a-uuid":"x","multica:agent:22222222-2222-4222-8222-222222222222":"` + token + `","multica:user:33333333-3333-4333-8333-333333333333":"short","multica:user:44444444-4444-4444-8444-444444444444":"` + token + ` extra"}`
	got = parseMoctHumanTokens(mixed)
	if len(got) != 1 || got[userA] != token {
		t.Fatalf("mixed parsed = %v, want only the valid entry", got)
	}
}

func TestLoadMoctHumanTokensPrefersFileAndFailsClosed(t *testing.T) {
	const (
		userA = "multica:user:11111111-1111-4111-8111-111111111111"
		userB = "multica:user:22222222-2222-4222-8222-222222222222"
		token = "human-token-0123456789abcdef0123456789"
	)
	dir := t.TempDir()
	file := filepath.Join(dir, "human-tokens.json")
	if err := os.WriteFile(file, []byte(`{"`+userA+`":"`+token+`"}`), 0o600); err != nil {
		t.Fatalf("write registry: %v", err)
	}
	inline := `{"` + userB + `":"` + token + `"}`
	got := loadMoctHumanTokens(file, inline)
	if len(got) != 1 || got[userA] != token {
		t.Fatalf("file registry = %v, want file to win over inline env", got)
	}
	if got := loadMoctHumanTokens(filepath.Join(dir, "missing.json"), inline); len(got) != 0 {
		t.Fatalf("missing file = %v, want fail closed (no inline fallback)", got)
	}
	if got := loadMoctHumanTokens("", inline); len(got) != 1 || got[userB] != token {
		t.Fatalf("inline registry = %v", got)
	}
	if !strings.Contains(inline, userB) {
		t.Fatal("test setup")
	}
}
