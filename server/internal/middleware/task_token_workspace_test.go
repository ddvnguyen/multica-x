package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Fixtures for the GitHub #9403 regression tests. The token is bound to
// workspace A; B is a different workspace the agent's user can see.
const (
	ttTestToken   = "mat_test_9403_token"
	ttWorkspaceA  = "0a0a0a0a-0000-4000-8000-00000000000a"
	ttWorkspaceB  = "0b0b0b0b-0000-4000-8000-00000000000b"
	ttUserID      = "11111111-0000-4000-8000-000000000001"
	ttAgentID     = "22222222-0000-4000-8000-000000000002"
	ttTaskID      = "33333333-0000-4000-8000-000000000003"
	ttSlugA       = "ws-a"
	ttSlugB       = "ws-b"
	ttSlugDBError = "ws-db-error"
)

// fakeTaskTokenDB is a minimal db.DBTX that answers the queries the
// task-token path issues: GetTaskTokenByHash and GetWorkspaceBySlug, and for
// a cross-workspace target GetDelegatedSubscriptionFacts and
// GetMemberByUserAndWorkspace. Anything else fails the test, so an unexpected
// query on this path is caught rather than silently returning zero values.
type fakeTaskTokenDB struct {
	t         *testing.T
	lookupErr error

	originatorID        string
	agentOwnerID        string
	allowCrossWorkspace bool
	// rootSource labels the first run of the chain; empty means no such run.
	rootSource string
	// delegatorsMissingAdmin / delegatorsMissingCross model a delegator in
	// the lineage that does not hold the opt-in. No delegation is modelled
	// by default, so the facts read as "every delegator holds it" — what the
	// query returns when there are no delegators at all (M-752 R3).
	delegatorsMissingAdmin bool
	delegatorsMissingCross bool
	// roles maps a user and a workspace to the user's role there.
	roles map[[2]string]string
}

func (f *fakeTaskTokenDB) Exec(context.Context, string, ...interface{}) (pgconn.CommandTag, error) {
	f.t.Errorf("unexpected Exec on task-token auth path")
	return pgconn.CommandTag{}, errors.New("unexpected Exec")
}

func (f *fakeTaskTokenDB) Query(context.Context, string, ...interface{}) (pgx.Rows, error) {
	f.t.Errorf("unexpected Query on task-token auth path")
	return nil, errors.New("unexpected Query")
}

func (f *fakeTaskTokenDB) QueryRow(_ context.Context, sql string, args ...interface{}) pgx.Row {
	switch {
	case strings.Contains(sql, "name: GetTaskTokenByHash"):
		if len(args) != 1 || args[0] != auth.HashToken(ttTestToken) {
			return fakeRow{err: pgx.ErrNoRows}
		}
		if f.lookupErr != nil {
			return fakeRow{err: f.lookupErr}
		}
		return fakeRow{scan: func(dest ...any) {
			*dest[0].(*pgtype.UUID) = util.MustParseUUID("44444444-0000-4000-8000-000000000004")
			*dest[2].(*pgtype.UUID) = util.MustParseUUID(ttTaskID)
			*dest[3].(*pgtype.UUID) = util.MustParseUUID(ttAgentID)
			*dest[4].(*pgtype.UUID) = util.MustParseUUID(ttWorkspaceA)
			*dest[5].(*pgtype.UUID) = util.MustParseUUID(ttUserID)
			if f.originatorID != "" {
				*dest[8].(*pgtype.UUID) = util.MustParseUUID(f.originatorID)
			}
			if f.agentOwnerID != "" {
				*dest[10].(*pgtype.UUID) = util.MustParseUUID(f.agentOwnerID)
			}
			*dest[12].(*bool) = f.allowCrossWorkspace
		}}
	case strings.Contains(sql, "name: GetDelegatedSubscriptionFacts"):
		if f.rootSource == "" {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{scan: func(dest ...any) {
			*dest[0].(*pgtype.UUID) = util.MustParseUUID(f.originatorID)
			*dest[1].(*pgtype.Text) = pgtype.Text{String: f.rootSource, Valid: true}
			*dest[2].(*bool) = !f.delegatorsMissingAdmin
			*dest[3].(*bool) = !f.delegatorsMissingCross
		}}
	case strings.Contains(sql, "name: GetMemberByUserAndWorkspace "):
		user, workspace := args[0].(pgtype.UUID), args[1].(pgtype.UUID)
		role, ok := f.roles[[2]string{util.UUIDToString(user), util.UUIDToString(workspace)}]
		if !ok {
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{scan: func(dest ...any) {
			*dest[1].(*pgtype.UUID) = workspace
			*dest[2].(*pgtype.UUID) = user
			*dest[3].(*string) = role
		}}
	case strings.Contains(sql, "name: GetWorkspaceBySlug"):
		var id string
		switch args[0] {
		case ttSlugA:
			id = ttWorkspaceA
		case ttSlugB:
			id = ttWorkspaceB
		case ttSlugDBError:
			return fakeRow{err: errors.New("connection reset")}
		default:
			return fakeRow{err: pgx.ErrNoRows}
		}
		return fakeRow{scan: func(dest ...any) {
			*dest[0].(*pgtype.UUID) = util.MustParseUUID(id)
		}}
	}
	f.t.Errorf("unexpected QueryRow on task-token auth path: %s", sql)
	return fakeRow{err: errors.New("unexpected QueryRow")}
}

type fakeRow struct {
	err  error
	scan func(dest ...any)
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	r.scan(dest...)
	return nil
}

func TestAuth_TaskTokenLookupFailure(t *testing.T) {
	for _, tc := range []struct {
		name          string
		lookupErr     error
		cancelRequest bool
		wantStatus    int
		wantBody      string
	}{
		{"no active token", fmt.Errorf("lookup: %w", pgx.ErrNoRows), false, http.StatusUnauthorized, `{"error":"invalid token"}`},
		{"database timeout", context.DeadlineExceeded, false, http.StatusServiceUnavailable, `{"error":"task token lookup unavailable"}`},
		{"database connection error", errors.New("database connection reset"), false, http.StatusServiceUnavailable, `{"error":"task token lookup unavailable"}`},
		// A client that disconnects mid-lookup is not a server failure:
		// report 499 so the request log and 5xx metrics stay clean.
		{"client closed request", fmt.Errorf("lookup: %w", context.Canceled), true, StatusClientClosedRequest, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := Auth(db.New(&fakeTaskTokenDB{t: t, lookupErr: tc.lookupErr}), nil, nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("failed lookup reached the protected handler")
			}))
			req := httptest.NewRequest(http.MethodGet, "/api/issues", nil)
			req.Header.Set("Authorization", "Bearer "+ttTestToken)
			if tc.cancelRequest {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != tc.wantStatus || strings.TrimSpace(rr.Body.String()) != tc.wantBody {
				t.Fatalf("got HTTP %d %s; want HTTP %d %s", rr.Code, rr.Body.String(), tc.wantStatus, tc.wantBody)
			}
		})
	}
}

// TestAuth_TaskTokenWorkspaceSelectors drives the real Auth middleware with a
// mat_ token bound to workspace A and asserts that an explicit selector for
// any other workspace is refused before the handler runs, instead of being
// silently replaced by A (GitHub #9403).
func TestAuth_TaskTokenWorkspaceSelectors(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		target     string
		headers    map[string][]string
		wantStatus int
	}{
		// Allowed: no selector, or selectors that all name A.
		{name: "no selector", method: "GET", target: "/api/projects", wantStatus: http.StatusOK},
		{name: "header id same", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceA}}, wantStatus: http.StatusOK},
		{name: "header id same, uppercase", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {strings.ToUpper(ttWorkspaceA)}}, wantStatus: http.StatusOK},
		{name: "query id same", method: "GET", target: "/api/projects?workspace_id=" + ttWorkspaceA, wantStatus: http.StatusOK},
		{name: "header slug same", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-Slug": {ttSlugA}}, wantStatus: http.StatusOK},
		{name: "query slug same", method: "GET", target: "/api/projects?workspace_slug=" + ttSlugA, wantStatus: http.StatusOK},
		{name: "all selectors same", method: "POST",
			target:     "/api/issues?workspace_id=" + ttWorkspaceA + "&workspace_slug=" + ttSlugA,
			headers:    map[string][]string{"X-Workspace-ID": {ttWorkspaceA}, "X-Workspace-Slug": {ttSlugA}},
			wantStatus: http.StatusOK},
		{name: "empty query id is no selector", method: "GET", target: "/api/projects?workspace_id=", wantStatus: http.StatusOK},

		// Conflicts: each selector on its own.
		{name: "header id conflict", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceB}}, wantStatus: http.StatusForbidden},
		{name: "query id conflict", method: "GET", target: "/api/projects?workspace_id=" + ttWorkspaceB, wantStatus: http.StatusForbidden},
		{name: "header slug conflict", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-Slug": {ttSlugB}}, wantStatus: http.StatusForbidden},
		{name: "query slug conflict", method: "GET", target: "/api/projects?workspace_slug=" + ttSlugB, wantStatus: http.StatusForbidden},

		// Contradicting selectors and duplicated parameters.
		{name: "header A, query B", method: "GET", target: "/api/projects?workspace_id=" + ttWorkspaceB,
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceA}}, wantStatus: http.StatusForbidden},
		{name: "id A, slug B", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceA}, "X-Workspace-Slug": {ttSlugB}}, wantStatus: http.StatusForbidden},
		{name: "duplicate query id A then B", method: "GET",
			target: "/api/projects?workspace_id=" + ttWorkspaceA + "&workspace_id=" + ttWorkspaceB, wantStatus: http.StatusForbidden},
		{name: "duplicate header id A then B", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceA, ttWorkspaceB}}, wantStatus: http.StatusForbidden},
		{name: "duplicate query slug A then B", method: "GET",
			target: "/api/projects?workspace_slug=" + ttSlugA + "&workspace_slug=" + ttSlugB, wantStatus: http.StatusForbidden},

		// Unresolvable selectors never fall back to A.
		{name: "malformed header id", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-ID": {"not-a-uuid"}}, wantStatus: http.StatusBadRequest},
		{name: "malformed query id", method: "GET", target: "/api/projects?workspace_id=nope", wantStatus: http.StatusBadRequest},
		{name: "unknown slug", method: "GET", target: "/api/projects",
			headers: map[string][]string{"X-Workspace-Slug": {"does-not-exist"}}, wantStatus: http.StatusNotFound},
		{name: "slug lookup db error", method: "GET", target: "/api/projects?workspace_slug=" + ttSlugDBError,
			wantStatus: http.StatusInternalServerError},

		// Query strings that url.Query() would partially drop must be
		// refused outright, not read as "no selector" (PR #9422 review).
		{name: "bad escape in workspace_id", method: "POST",
			target: "/api/projects?workspace_id=" + ttWorkspaceB + "%zz", wantStatus: http.StatusBadRequest},
		{name: "bad escape in workspace_slug", method: "POST",
			target: "/api/projects?workspace_slug=ws-b%zz", wantStatus: http.StatusBadRequest},
		{name: "unencoded semicolon", method: "POST",
			target: "/api/projects?workspace_id=" + ttWorkspaceB + ";ignored=1", wantStatus: http.StatusBadRequest},
		{name: "valid A then malformed B", method: "POST",
			target:     "/api/projects?workspace_id=" + ttWorkspaceA + "&workspace_id=" + ttWorkspaceB + "%zz",
			wantStatus: http.StatusBadRequest},
		{name: "malformed non-selector param", method: "POST",
			target: "/api/projects?workspace_id=" + ttWorkspaceA + "&q=%zz", wantStatus: http.StatusBadRequest},
		{name: "encoded values still accepted", method: "GET",
			target: "/api/projects?workspace_slug=ws%2Da&q=a%20b", wantStatus: http.StatusOK},

		// Writes, including an auth-only route that never reaches the
		// workspace middleware.
		{name: "POST conflict", method: "POST", target: "/api/issues",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceB}}, wantStatus: http.StatusForbidden},
		{name: "PATCH conflict", method: "PATCH", target: "/api/issues/x?workspace_slug=" + ttSlugB, wantStatus: http.StatusForbidden},
		{name: "upload conflict", method: "POST", target: "/api/upload-file",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceB}}, wantStatus: http.StatusForbidden},
		{name: "upload same", method: "POST", target: "/api/upload-file",
			headers: map[string][]string{"X-Workspace-ID": {ttWorkspaceA}}, wantStatus: http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			queries := db.New(&fakeTaskTokenDB{t: t})
			var called bool
			var gotWorkspace, gotSource string
			handler := Auth(queries, nil, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				gotWorkspace = r.Header.Get("X-Workspace-ID")
				gotSource = r.Header.Get("X-Actor-Source")
				w.WriteHeader(http.StatusOK)
			}))

			req := httptest.NewRequest(tc.method, tc.target, nil)
			req.Header.Set("Authorization", "Bearer "+ttTestToken)
			for k, vs := range tc.headers {
				for _, v := range vs {
					req.Header.Add(k, v)
				}
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantStatus != http.StatusOK {
				if called {
					t.Fatalf("handler must not run when the selector is rejected")
				}
				if tc.wantStatus == http.StatusForbidden && !strings.Contains(w.Body.String(), errTaskTokenWorkspaceMismatch) {
					t.Fatalf("403 body = %s, want %q", w.Body.String(), errTaskTokenWorkspaceMismatch)
				}
				return
			}
			if !called {
				t.Fatalf("handler was not called")
			}
			// Accepted requests still carry the token's binding, in
			// canonical form, as the single X-Workspace-ID value.
			if gotWorkspace != ttWorkspaceA {
				t.Fatalf("X-Workspace-ID = %q, want bound workspace %q", gotWorkspace, ttWorkspaceA)
			}
			if gotSource != "task_token" {
				t.Fatalf("X-Actor-Source = %q, want task_token", gotSource)
			}
		})
	}
}

// TestAuth_JWTWorkspaceSelectorUntouched is the control for the task-token
// check: human JWT sessions keep choosing their workspace through headers,
// and Auth must neither validate nor rewrite that choice.
func TestAuth_JWTWorkspaceSelectorUntouched(t *testing.T) {
	var gotWorkspace string
	handler := Auth(nil, nil, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotWorkspace = r.Header.Get("X-Workspace-ID")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest("GET", "/api/projects?workspace_slug=anything", nil)
	req.Header.Set("Authorization", "Bearer "+generateToken(validClaims(), auth.JWTSecret()))
	req.Header.Set("X-Workspace-ID", ttWorkspaceB)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", w.Code, w.Body.String())
	}
	if gotWorkspace != ttWorkspaceB {
		t.Fatalf("X-Workspace-ID = %q, want client value %q", gotWorkspace, ttWorkspaceB)
	}
}

const (
	ttOriginatorID = "55555555-0000-4000-8000-000000000005"
	ttAgentOwnerID = "66666666-0000-4000-8000-000000000006"
)

// crossWorkspaceDB is a run allowed to act in workspace B: its agent opted
// in, a person prompted it, and everyone behind it is a member there.
func crossWorkspaceDB(t *testing.T) *fakeTaskTokenDB {
	return &fakeTaskTokenDB{
		t:                   t,
		originatorID:        ttOriginatorID,
		agentOwnerID:        ttAgentOwnerID,
		allowCrossWorkspace: true,
		rootSource:          "direct_human",
		roles: map[[2]string]string{
			{ttUserID, ttWorkspaceA}:       "owner",
			{ttOriginatorID, ttWorkspaceA}: "owner",
			{ttAgentOwnerID, ttWorkspaceA}: "owner",
			{ttUserID, ttWorkspaceB}:       "owner",
			{ttOriginatorID, ttWorkspaceB}: "member",
			{ttAgentOwnerID, ttWorkspaceB}: "admin",
		},
	}
}

// crossWorkspaceDenials each remove one condition of crossWorkspaceDB.
var crossWorkspaceDenials = []struct {
	name     string
	change   func(*fakeTaskTokenDB)
	wantBody string
}{
	{"agent did not opt in", func(f *fakeTaskTokenDB) { f.allowCrossWorkspace = false }, errTaskTokenWorkspaceMismatch},
	{"no originator", func(f *fakeTaskTokenDB) { f.originatorID = "" }, errTaskTokenWorkspaceMismatch},
	{"armed trigger started the chain", func(f *fakeTaskTokenDB) { f.rootSource = "trigger_owner" }, errTaskTokenWorkspaceMismatch},
	{"chain start unknown", func(f *fakeTaskTokenDB) { f.rootSource = "" }, errTaskTokenWorkspaceMismatch},
	{"runtime owner not a member", func(f *fakeTaskTokenDB) { delete(f.roles, [2]string{ttUserID, ttWorkspaceB}) }, ErrTaskRunPersonNotMember.Error()},
	{"agent owner not a member", func(f *fakeTaskTokenDB) { delete(f.roles, [2]string{ttAgentOwnerID, ttWorkspaceB}) }, ErrTaskRunPersonNotMember.Error()},
	{"originator not a member", func(f *fakeTaskTokenDB) { delete(f.roles, [2]string{ttOriginatorID, ttWorkspaceB}) }, ErrTaskRunPersonNotMember.Error()},
}

func serveTaskToken(handler http.Handler, target string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", target, nil)
	req.Header.Set("Authorization", "Bearer "+ttTestToken)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func TestAuth_TaskTokenCrossWorkspaceSelectors(t *testing.T) {
	serve := func(fake *fakeTaskTokenDB, target string, headers map[string]string) (*httptest.ResponseRecorder, string) {
		var got string
		handler := Auth(db.New(fake), nil, nil, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("X-Workspace-ID")
		}))
		return serveTaskToken(handler, target, headers), got
	}

	allowed := []struct {
		name    string
		target  string
		headers map[string]string
		want    string
	}{
		{"no selector stays bound", "/api/projects", nil, ttWorkspaceA},
		{"header id", "/api/projects", map[string]string{"X-Workspace-ID": ttWorkspaceB}, ttWorkspaceB},
		{"header slug", "/api/projects", map[string]string{"X-Workspace-Slug": ttSlugB}, ttWorkspaceB},
		{"query id", "/api/projects?workspace_id=" + ttWorkspaceB, nil, ttWorkspaceB},
		{"query slug", "/api/projects?workspace_slug=" + ttSlugB, nil, ttWorkspaceB},
		{"agreeing selectors", "/api/projects?workspace_id=" + ttWorkspaceB, map[string]string{"X-Workspace-Slug": ttSlugB}, ttWorkspaceB},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			w, got := serve(crossWorkspaceDB(t), tc.target, tc.headers)
			if w.Code != http.StatusOK || got != tc.want {
				t.Fatalf("status = %d, workspace = %q, want 200 and %q (body %s)", w.Code, got, tc.want, w.Body.String())
			}
		})
	}

	for _, tc := range crossWorkspaceDenials {
		t.Run(tc.name, func(t *testing.T) {
			fake := crossWorkspaceDB(t)
			tc.change(fake)
			w, got := serve(fake, "/api/projects", map[string]string{"X-Workspace-ID": ttWorkspaceB})
			if w.Code != http.StatusForbidden || got != "" || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("status = %d, body %s, want 403 %q before the handler", w.Code, w.Body.String(), tc.wantBody)
			}
		})
	}

	conflicts := []struct {
		name    string
		target  string
		headers map[string]string
	}{
		{"header A, query B", "/api/projects?workspace_id=" + ttWorkspaceB, map[string]string{"X-Workspace-ID": ttWorkspaceA}},
		{"header B, slug A", "/api/projects", map[string]string{"X-Workspace-ID": ttWorkspaceB, "X-Workspace-Slug": ttSlugA}},
		{"query B then A", "/api/projects?workspace_id=" + ttWorkspaceB + "&workspace_id=" + ttWorkspaceA, nil},
	}
	for _, tc := range conflicts {
		t.Run(tc.name, func(t *testing.T) {
			w, got := serve(crossWorkspaceDB(t), tc.target, tc.headers)
			if w.Code != http.StatusForbidden || got != "" {
				t.Fatalf("status = %d, want 403 before the handler (body %s)", w.Code, w.Body.String())
			}
		})
	}
}

// A route that names its workspace in the URL picks the target for a request
// that sent no selector.
func TestWorkspaceMiddleware_TaskTokenCrossWorkspaceURL(t *testing.T) {
	serve := func(fake *fakeTaskTokenDB, workspaceID string, headers map[string]string, roles ...string) (*httptest.ResponseRecorder, string) {
		queries := db.New(fake)
		var got string
		router := chi.NewRouter()
		router.Use(Auth(queries, nil, nil, nil))
		gate := RequireWorkspaceMemberFromURL(queries, "id")
		if len(roles) > 0 {
			gate = RequireWorkspaceRoleFromURL(queries, "id", roles...)
		}
		router.With(gate).Get("/api/workspaces/{id}", func(w http.ResponseWriter, r *http.Request) {
			member, _ := MemberFromContext(r.Context())
			got = r.Header.Get("X-Workspace-ID") + " " + member.Role
		})
		return serveTaskToken(router, "/api/workspaces/"+workspaceID, headers), got
	}

	t.Run("bound workspace", func(t *testing.T) {
		w, got := serve(crossWorkspaceDB(t), ttWorkspaceA, nil)
		if w.Code != http.StatusOK || got != ttWorkspaceA+" owner" {
			t.Fatalf("status = %d, got %q (body %s)", w.Code, got, w.Body.String())
		}
	})
	t.Run("other workspace at the lowest role behind the run", func(t *testing.T) {
		w, got := serve(crossWorkspaceDB(t), ttWorkspaceB, nil)
		if w.Code != http.StatusOK || got != ttWorkspaceB+" member" {
			t.Fatalf("status = %d, got %q (body %s)", w.Code, got, w.Body.String())
		}
		if w, _ := serve(crossWorkspaceDB(t), ttWorkspaceB, nil, "owner", "admin"); w.Code != http.StatusForbidden {
			t.Fatalf("admin route status = %d, want 403", w.Code)
		}
	})
	t.Run("selector for the bound workspace", func(t *testing.T) {
		w, _ := serve(crossWorkspaceDB(t), ttWorkspaceB, map[string]string{"X-Workspace-ID": ttWorkspaceA})
		if w.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body %s)", w.Code, w.Body.String())
		}
	})
	for _, tc := range crossWorkspaceDenials {
		t.Run(tc.name, func(t *testing.T) {
			fake := crossWorkspaceDB(t)
			tc.change(fake)
			w, got := serve(fake, ttWorkspaceB, nil)
			if w.Code != http.StatusForbidden || got != "" || !strings.Contains(w.Body.String(), tc.wantBody) {
				t.Fatalf("status = %d, body %s, want 403 %q before the handler", w.Code, w.Body.String(), tc.wantBody)
			}
		})
	}
}
