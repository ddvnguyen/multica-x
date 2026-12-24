package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func contextSummaryRequest(method, wsID, scopeType, scopeID string, body any) *http.Request {
	req := newRequest(method, "/api/workspaces/"+wsID+"/mmx/context-summaries/"+scopeType+"/"+scopeID, body)
	return withURLParams(req, "id", wsID, "scope_type", scopeType, "scope_id", scopeID)
}

func contextSummaryCandidatesRequest(wsID string, query string) *http.Request {
	req := newRequest(http.MethodGet, "/api/workspaces/"+wsID+"/mmx/context-summaries/candidates"+query, nil)
	return withURLParam(req, "id", wsID)
}

func setContextSummaryFlag(t *testing.T, enabled bool) {
	t.Helper()
	orig := testHandler.FeatureFlags
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxContextSummary, featureflag.Rule{Default: enabled})
	testHandler.FeatureFlags = featureflag.NewService(provider)
	t.Cleanup(func() { testHandler.FeatureFlags = orig })
}

func validSummaryBody() map[string]any {
	return map[string]any{
		"summary_md":        "Digest from a local model.",
		"watermark_at":      time.Now().UTC().Add(-time.Hour).Format(time.RFC3339),
		"watermark_item_id": uuid.NewString(),
		"source_count":      8,
		"model":             "qwen4-35b",
	}
}

type contextSummaryFixture struct {
	issueID  string
	digestID string
}

func newContextSummaryFixture(t *testing.T) contextSummaryFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	issueID := dbfx.Issue(t, "context summary fixture", testutil.Cols{"status": "in_progress"})
	digestID := dbfx.Insert(t, "mmx_context_summary", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"scope_type":   "issue",
		"scope_id":     issueID,
		"summary_md":   "cached digest",
		"watermark_at": testutil.Raw("now() - interval '1 hour'"),
		"model":        "qwen4",
		"source_count": 4,
	})
	return contextSummaryFixture{issueID: issueID, digestID: digestID}
}

// The flag defaults off: the gate itself must return 404 and never reach the
// handler, while a nil service keeps the safe default.
func TestContextSummaryGateOffState(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	serve := func(flags *featureflag.Service) int {
		called = false
		rec := httptest.NewRecorder()
		h := &Handler{FeatureFlags: flags}
		h.RequireMmxContextSummary(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
		return rec.Code
	}
	if code := serve(nil); code != http.StatusNotFound || called {
		t.Fatalf("nil flags: code=%d called=%v, want 404/false", code, called)
	}
	provider := featureflag.NewStaticProvider()
	hFlags := featureflag.NewService(provider)
	if code := serve(hFlags); code != http.StatusNotFound || called {
		t.Fatalf("unset flag: code=%d called=%v, want 404/false", code, called)
	}
	provider.Set(featureflags.MmxContextSummary, featureflag.Rule{Default: true})
	if code := serve(hFlags); code != http.StatusOK || !called {
		t.Fatalf("on flag: code=%d called=%v, want 200/true", code, called)
	}
}

// Advisory prose is written into other agents' cold-start prompts: only
// owners/admins and management agents (Orchestrator/Lead) may write it.
func TestContextSummaryPutRoleCheck(t *testing.T) {
	setContextSummaryFlag(t, true)
	f := newContextSummaryFixture(t)

	admin := dbfx.User(t, "summary admin", "summary-admin-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, admin, "admin")
	member := dbfx.User(t, "summary member", "summary-member-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, member, "member")

	call := func(userID, name string, body any) int {
		req := contextSummaryRequest(http.MethodPut, testWorkspaceID, "issue", f.issueID, body)
		req.Header.Set("X-User-ID", userID)
		rec := httptest.NewRecorder()
		testHandler.contextSummaryPut(rec, req)
		return rec.Code
	}
	if code := call(testUserID, "owner", validSummaryBody()); code != http.StatusOK {
		t.Fatalf("owner PUT = %d, want 200", code)
	}
	if code := call(admin, "admin", validSummaryBody()); code != http.StatusOK {
		t.Fatalf("admin PUT = %d, want 200", code)
	}
	if code := call(member, "member", validSummaryBody()); code != http.StatusForbidden {
		t.Fatalf("member PUT = %d, want 403", code)
	}

	runtimeID := dbfx.Runtime(t, "summary-role-runtime", testutil.Cols{"provider": "claude", "status": "online"})
	engineerID := dbfx.Agent(t, "summary engineer agent", runtimeID, testutil.Cols{"role": "engineer"})
	managementID := dbfx.Agent(t, "summary management agent", runtimeID, testutil.Cols{"role": "management"})
	leadRoleID := dbfx.Agent(t, "summary lead role", "", testutil.Cols{"subtype": "role", "tier_role": "management"})
	agentCall := func(agentID string) int {
		req := contextSummaryRequest(http.MethodPut, testWorkspaceID, "issue", f.issueID, validSummaryBody())
		req.Header.Set("X-Task-ID", uuid.NewString())
		req.Header.Set("X-Agent-ID", agentID)
		req.Header.Set("X-Actor-Source", "task_token")
		rec := httptest.NewRecorder()
		testHandler.contextSummaryPut(rec, req)
		return rec.Code
	}
	if code := agentCall(engineerID); code != http.StatusForbidden {
		t.Fatalf("engineer agent PUT = %d, want 403", code)
	}
	if code := agentCall(managementID); code != http.StatusOK {
		t.Fatalf("management agent PUT = %d, want 200", code)
	}
	if code := agentCall(leadRoleID); code != http.StatusOK {
		t.Fatalf("lead role PUT = %d, want 200", code)
	}
}

func TestContextSummaryPrivateProjectVisibility(t *testing.T) {
	setContextSummaryFlag(t, true)
	projectID := dbfx.Project(t, "private digest project", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	issueID := dbfx.Issue(t, "private digest issue", testutil.Cols{"project_id": projectID})
	dbfx.Insert(t, "mmx_context_summary", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"scope_type":   "issue",
		"scope_id":     issueID,
		"summary_md":   "private digest",
		"watermark_at": testutil.Raw("now() - interval '1 hour'"),
		"model":        "qwen4",
	})
	dbfx.Comment(t, issueID, "one comment")

	insider := dbfx.User(t, "digest insider", "digest-insider-"+uuid.NewString()+"@example.test")
	outsider := dbfx.User(t, "digest outsider", "digest-outsider-"+uuid.NewString()+"@example.test")
	for _, userID := range []string{insider, outsider} {
		dbfx.Member(t, testWorkspaceID, userID, "admin")
	}
	dbfx.InsertNoID(t, "project_member", testutil.Cols{
		"workspace_id": testWorkspaceID, "project_id": projectID, "user_id": insider,
	}, "project_id = $1 AND user_id = $2", projectID, insider)

	call := func(method string, userID string, body any) int {
		req := contextSummaryRequest(method, testWorkspaceID, "issue", issueID, body)
		req.Header.Set("X-User-ID", userID)
		rec := httptest.NewRecorder()
		switch method {
		case http.MethodGet:
			testHandler.contextSummaryGet(rec, req)
		case http.MethodPut:
			testHandler.contextSummaryPut(rec, req)
		}
		return rec.Code
	}
	if code := call(http.MethodGet, outsider, nil); code != http.StatusNotFound {
		t.Fatalf("outsider GET = %d, want 404", code)
	}
	if code := call(http.MethodGet, insider, nil); code != http.StatusOK {
		t.Fatalf("insider GET = %d, want 200", code)
	}
	if code := call(http.MethodPut, outsider, validSummaryBody()); code != http.StatusNotFound {
		t.Fatalf("outsider PUT = %d, want 404", code)
	}
	if code := call(http.MethodPut, insider, validSummaryBody()); code != http.StatusOK {
		t.Fatalf("insider PUT = %d, want 200", code)
	}

	listIDs := func(userID string) []string {
		req := contextSummaryCandidatesRequest(testWorkspaceID, "?min_comments=1")
		req.Header.Set("X-User-ID", userID)
		rec := httptest.NewRecorder()
		testHandler.contextSummaryCandidates(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates = %d: %s", rec.Code, rec.Body.String())
		}
		var rows []struct {
			IssueID string `json:"issue_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode candidates: %v", err)
		}
		ids := []string{}
		for _, row := range rows {
			ids = append(ids, row.IssueID)
		}
		return ids
	}
	contains := func(ids []string, id string) bool {
		for _, v := range ids {
			if v == id {
				return true
			}
		}
		return false
	}
	if contains(listIDs(outsider), issueID) {
		t.Fatal("candidates leaked a private-project issue id to an outsider")
	}
	if !contains(listIDs(insider), issueID) {
		t.Fatal("candidates hid the issue from a project member")
	}
}

// The hidden-project filter must run inside the SQL before LIMIT: a newer
// private issue the caller may not see must not occupy the only page slot and
// starve a visible one.
func TestContextSummaryCandidatesHiddenIssuesDoNotStarveVisible(t *testing.T) {
	setContextSummaryFlag(t, true)
	projectID := dbfx.Project(t, "private starve project", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	// Future timestamps keep both rows at the top of the updated_at order even
	// when other tests leave candidates behind in the shared workspace.
	hiddenIssue := dbfx.Issue(t, "private newer issue", testutil.Cols{
		"project_id": projectID,
		"updated_at": testutil.Raw("now() + interval '2 minutes'"),
	})
	visibleIssue := dbfx.Issue(t, "visible older issue", testutil.Cols{
		"updated_at": testutil.Raw("now() + interval '1 minute'"),
	})
	dbfx.Comment(t, hiddenIssue, "private comment")
	dbfx.Comment(t, visibleIssue, "visible comment")

	outsider := dbfx.User(t, "starve outsider", "starve-outsider-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, outsider, "admin")

	req := contextSummaryCandidatesRequest(testWorkspaceID, "?min_comments=1&limit=1")
	req.Header.Set("X-User-ID", outsider)
	rec := httptest.NewRecorder()
	testHandler.contextSummaryCandidates(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("candidates = %d: %s", rec.Code, rec.Body.String())
	}
	var rows []struct {
		IssueID string `json:"issue_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode candidates: %v", err)
	}
	if len(rows) != 1 || rows[0].IssueID != visibleIssue {
		t.Fatalf("limit=1 candidates = %+v, want only the visible issue %s (hidden %s must not fill the page)", rows, visibleIssue, hiddenIssue)
	}
}

func TestContextSummaryPutValidation(t *testing.T) {
	setContextSummaryFlag(t, true)
	f := newContextSummaryFixture(t)

	cases := []struct {
		name string
		body func() map[string]any
		want int
	}{
		{"empty summary", func() map[string]any { b := validSummaryBody(); b["summary_md"] = ""; return b }, http.StatusBadRequest},
		{"6001 runes", func() map[string]any {
			b := validSummaryBody()
			b["summary_md"] = strings.Repeat("界", 6001)
			return b
		}, http.StatusBadRequest},
		{"6000 multibyte runes", func() map[string]any {
			b := validSummaryBody()
			b["summary_md"] = strings.Repeat("界", 6000)
			return b
		}, http.StatusOK},
		{"empty model", func() map[string]any { b := validSummaryBody(); b["model"] = ""; return b }, http.StatusBadRequest},
		{"long model", func() map[string]any { b := validSummaryBody(); b["model"] = strings.Repeat("m", 61); return b }, http.StatusBadRequest},
		{"bad watermark", func() map[string]any { b := validSummaryBody(); b["watermark_at"] = "not-a-time"; return b }, http.StatusBadRequest},
		{"bad watermark id", func() map[string]any { b := validSummaryBody(); b["watermark_item_id"] = "nope"; return b }, http.StatusBadRequest},
		{"negative source count", func() map[string]any { b := validSummaryBody(); b["source_count"] = -1; return b }, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := contextSummaryRequest(http.MethodPut, testWorkspaceID, "issue", f.issueID, tc.body())
			rec := httptest.NewRecorder()
			testHandler.contextSummaryPut(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("PUT = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	for _, tc := range []struct {
		name      string
		scopeType string
		scopeID   string
		want      int
	}{
		{"invalid scope type", "widget", f.issueID, http.StatusBadRequest},
		{"thread is not authorized yet", "thread", f.issueID, http.StatusNotFound},
		{"invalid scope id", "issue", "not-a-uuid", http.StatusBadRequest},
		{"missing issue", "issue", uuid.NewString(), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := contextSummaryRequest(http.MethodPut, testWorkspaceID, tc.scopeType, tc.scopeID, validSummaryBody())
			rec := httptest.NewRecorder()
			testHandler.contextSummaryPut(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("PUT = %d, want %d: %s", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// http.MaxBytesReader caps the body before JSON decoding.
	big := validSummaryBody()
	big["summary_md"] = strings.Repeat("a", 70<<10)
	req := contextSummaryRequest(http.MethodPut, testWorkspaceID, "issue", f.issueID, big)
	rec := httptest.NewRecorder()
	testHandler.contextSummaryPut(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized body PUT = %d, want 400", rec.Code)
	}
}

func TestContextSummaryCandidateThresholdsAndWorkspaceFilter(t *testing.T) {
	setContextSummaryFlag(t, true)
	issueID := dbfx.Issue(t, "threshold issue")
	for i := 0; i < 8; i++ {
		dbfx.Comment(t, issueID, "a short comment")
	}
	otherWorkspace := dbfx.Workspace(t, "other workspace", "cs-other-"+uuid.NewString())
	dbfx.Insert(t, "comment", testutil.Cols{
		"workspace_id": otherWorkspace,
		"issue_id":     issueID,
		"author_type":  "member",
		"author_id":    testUserID,
		"content":      strings.Repeat("z", 12000),
	})

	call := func(query string) []string {
		req := contextSummaryCandidatesRequest(testWorkspaceID, query)
		rec := httptest.NewRecorder()
		testHandler.contextSummaryCandidates(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("candidates = %d: %s", rec.Code, rec.Body.String())
		}
		var rows []struct {
			IssueID  string `json:"issue_id"`
			NewChars int64  `json:"new_chars"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, row := range rows {
			ids = append(ids, row.IssueID)
			if row.IssueID == issueID && row.NewChars >= 12000 {
				t.Fatal("comment from another workspace was counted in new_chars")
			}
		}
		return ids
	}
	contains := func(ids []string) bool {
		for _, id := range ids {
			if id == issueID {
				return true
			}
		}
		return false
	}
	if !contains(call("?min_comments=8")) {
		t.Fatal("issue with 8 comments missing at min_comments=8")
	}
	if contains(call("?min_comments=9")) {
		t.Fatal("issue with 8 comments returned at min_comments=9")
	}
}

func TestContextSummaryFactsUseCurrentDecisionsAndStageCounts(t *testing.T) {
	setContextSummaryFlag(t, true)
	parent := dbfx.Issue(t, "facts parent", testutil.Cols{"status": "in_progress"})
	dbfx.Issue(t, "facts child one", testutil.Cols{"parent_issue_id": parent, "stage": 1})
	dbfx.Issue(t, "facts child two", testutil.Cols{"parent_issue_id": parent, "stage": 2})
	dbfx.Issue(t, "facts child three", testutil.Cols{"parent_issue_id": parent})

	commentID := dbfx.Comment(t, parent, "decision source")
	oldID := dbfx.Insert(t, "issue_decision_record", testutil.Cols{
		"id": uuid.NewString(), "workspace_id": testWorkspaceID, "issue_id": parent, "comment_id": commentID,
		"decided": "old decision", "rationale": "superseded", "source_kind": "comment", "actor_id": testUserID,
	})
	dbfx.Insert(t, "issue_decision_record", testutil.Cols{
		"id": uuid.NewString(), "workspace_id": testWorkspaceID, "issue_id": parent, "comment_id": commentID,
		"decided": "current decision\nsecond line", "rationale": "live", "source_kind": "comment",
		"actor_id": testUserID, "supersedes_id": oldID,
	})
	dbfx.Insert(t, "mmx_context_summary", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"scope_type":   "issue",
		"scope_id":     parent,
		"summary_md":   "digest",
		"watermark_at": testutil.Raw("now() - interval '1 hour'"),
		"model":        "qwen4",
	})

	req := contextSummaryRequest(http.MethodGet, testWorkspaceID, "issue", parent, nil)
	rec := httptest.NewRecorder()
	testHandler.contextSummaryGet(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Facts []string `json:"authoritative_facts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(resp.Facts, "\n")
	for _, want := range []string{"status=in_progress", "sub_issues_stage_1=1", "sub_issues_stage_2=1", "sub_issues_stage_unassigned=1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("facts missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "old decision") {
		t.Error("superseded decision shown as live")
	}
	if !strings.Contains(joined, "current decision second line") {
		t.Errorf("decision newlines were not collapsed: %s", joined)
	}
}

func TestContextSummaryRowsDeletedWithIssueAndWorkspace(t *testing.T) {
	setContextSummaryFlag(t, true)
	if testHandler == nil {
		t.Skip("database not available")
	}

	issueID := dbfx.Issue(t, "digest to delete with issue")
	dbfx.Insert(t, "mmx_context_summary", testutil.Cols{
		"workspace_id": testWorkspaceID, "scope_type": "issue", "scope_id": issueID,
		"summary_md": "digest", "watermark_at": testutil.Raw("now()"), "model": "qwen4",
	})
	issueReq := newRequest(http.MethodDelete, "/api/issues/"+issueID, nil)
	issueReq = withURLParam(issueReq, "id", issueID)
	testutil.Call(t, testHandler.DeleteIssue, issueReq).Want(http.StatusNoContent)
	var issueRows int
	dbfx.QueryRow(t, `SELECT count(*) FROM mmx_context_summary WHERE workspace_id = $1 AND scope_id = $2`, testWorkspaceID, issueID).Scan(&issueRows)
	if issueRows != 0 {
		t.Fatalf("%d digest rows survived issue deletion", issueRows)
	}

	slug := "digest-ws-delete-" + uuid.NewString()
	wsID := dbfx.Insert(t, "workspace", testutil.Cols{"name": "Digest delete workspace", "slug": slug})
	dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	wsIssueID := dbfx.Insert(t, "issue", testutil.Cols{
		"workspace_id": wsID, "title": "digest ws issue", "status": "todo",
		"creator_type": "member", "creator_id": testUserID, "number": 1,
	})
	dbfx.Insert(t, "mmx_context_summary", testutil.Cols{
		"workspace_id": wsID, "scope_type": "issue", "scope_id": wsIssueID,
		"summary_md": "digest", "watermark_at": testutil.Raw("now()"), "model": "qwen4",
	})
	wsReq := newRequest(http.MethodDelete, "/api/workspaces/"+wsID, nil)
	wsReq = withURLParam(wsReq, "id", wsID)
	testutil.Call(t, testHandler.DeleteWorkspace, wsReq).Want(http.StatusNoContent)
	var wsRows int
	testPool.QueryRow(context.Background(), `SELECT count(*) FROM mmx_context_summary WHERE workspace_id = $1`, wsID).Scan(&wsRows)
	if wsRows != 0 {
		t.Fatalf("%d digest rows survived workspace deletion", wsRows)
	}
}

// Non-management agents may not delete context summaries.
func TestContextSummaryDeleteRoleCheck(t *testing.T) {
	setContextSummaryFlag(t, true)
	f := newContextSummaryFixture(t)

	member := dbfx.User(t, "summary member2", "summary-member2-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, member, "member")

	req := contextSummaryRequest(http.MethodDelete, testWorkspaceID, "issue", f.issueID, nil)
	req.Header.Set("X-User-ID", member)
	rec := httptest.NewRecorder()
	testHandler.contextSummaryDelete(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member DELETE = %d, want 403", rec.Code)
	}
}
