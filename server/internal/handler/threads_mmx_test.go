package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func setThreadsFlag(t *testing.T, enabled bool) {
	t.Helper()
	orig := testHandler.FeatureFlags
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxThreads, featureflag.Rule{Default: enabled})
	testHandler.FeatureFlags = featureflag.NewService(provider)
	t.Cleanup(func() { testHandler.FeatureFlags = orig })
}

func threadResolveRequest(wsID, projectID, userID string) *http.Request {
	url := "/api/workspaces/" + wsID + "/mmx/threads/resolve"
	if projectID != "" {
		url += "?project_id=" + projectID
	}
	req := newRequest(http.MethodGet, url, nil)
	req = withURLParam(req, "id", wsID)
	if userID != "" {
		req.Header.Set("X-User-ID", userID)
	}
	return req
}

// M-1313: the mmx_threads flag defaults on; nil service stays 404 (harness
// compatibility) and an explicit false kill-switch returns 404.
func TestThreadsGateOffState(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	serve := func(flags *featureflag.Service) int {
		called = false
		rec := httptest.NewRecorder()
		h := &Handler{FeatureFlags: flags}
		h.RequireMmxThreads(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
		return rec.Code
	}
	if code := serve(nil); code != http.StatusNotFound || called {
		t.Fatalf("nil flags: code=%d called=%v, want 404/false", code, called)
	}
	provider := featureflag.NewStaticProvider()
	hFlags := featureflag.NewService(provider)
	if code := serve(hFlags); code != http.StatusOK || !called {
		t.Fatalf("unset flag: code=%d called=%v, want 200/true", code, called)
	}
	provider.Set(featureflags.MmxThreads, featureflag.Rule{Default: false})
	if code := serve(hFlags); code != http.StatusNotFound || called {
		t.Fatalf("off flag: code=%d called=%v, want 404/false", code, called)
	}
}

type threadFixture struct {
	threadID string
	issueID  string
	issue    db.Issue
}

// newThreadFixture inserts a backing issue + mmx_thread row directly and
// registers cleanup for both.
func newThreadFixture(t *testing.T, projectID string, allowed []string) threadFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	cols := testutil.Cols{"status": "backlog"}
	if projectID != "" {
		cols["project_id"] = projectID
	}
	issueID := dbfx.Issue(t, "thread backing issue", cols)
	threadCols := testutil.Cols{
		"workspace_id": testWorkspaceID,
		"issue_id":     issueID,
	}
	if projectID != "" {
		threadCols["project_id"] = projectID
	}
	if len(allowed) > 0 {
		threadCols["allowed_agent_ids"] = testutil.Raw("'" + joinUUIDs(allowed) + "'::uuid[]")
	}
	threadID := dbfx.Insert(t, "mmx_thread", threadCols)
	issue, err := testHandler.Queries.GetIssue(context.Background(), util.MustParseUUID(issueID))
	if err != nil {
		t.Fatalf("load backing issue: %v", err)
	}
	return threadFixture{threadID: threadID, issueID: issueID, issue: issue}
}

func joinUUIDs(ids []string) string {
	out := ""
	for i, id := range ids {
		if i > 0 {
			out += ","
		}
		out += id
	}
	return "{" + out + "}"
}

func TestThreadResolveCreatesOnceAndIsIdempotent(t *testing.T) {
	setThreadsFlag(t, true)
	if testHandler == nil {
		t.Skip("database not available")
	}
	projectID := dbfx.Project(t, "thread resolve project", nil)

	call := func() (int, mmxThreadResponse) {
		rec := httptest.NewRecorder()
		testHandler.resolveMmxThread(rec, threadResolveRequest(testWorkspaceID, projectID, testUserID))
		var resp mmxThreadResponse
		if rec.Code == http.StatusOK {
			if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode resolve response: %v", err)
			}
		}
		return rec.Code, resp
	}
	code, first := call()
	if code != http.StatusOK {
		t.Fatalf("first resolve = %d, want 200", code)
	}
	if first.IssueID == "" || first.ProjectID != projectID || !first.CanManage {
		t.Fatalf("first resolve = %+v, want issue+project+can_manage", first)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM mmx_thread WHERE id = $1`, first.ID)
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, first.IssueID)
	})
	code, second := call()
	if code != http.StatusOK || second.ID != first.ID || second.IssueID != first.IssueID {
		t.Fatalf("second resolve = %d %+v, want same thread %s", code, second, first.ID)
	}

	// Workspace scope (no project_id) resolves a distinct thread.
	rec := httptest.NewRecorder()
	testHandler.resolveMmxThread(rec, threadResolveRequest(testWorkspaceID, "", testUserID))
	if rec.Code != http.StatusOK {
		t.Fatalf("workspace resolve = %d, want 200", rec.Code)
	}
	var wsResp mmxThreadResponse
	if err := json.NewDecoder(rec.Body).Decode(&wsResp); err != nil {
		t.Fatalf("decode workspace resolve: %v", err)
	}
	if wsResp.ProjectID != "" || wsResp.IssueID == first.IssueID {
		t.Fatalf("workspace resolve = %+v, want distinct workspace thread", wsResp)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM mmx_thread WHERE id = $1`, wsResp.ID)
		testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, wsResp.IssueID)
	})
}

func TestThreadResolvePrivateProjectVisibility(t *testing.T) {
	setThreadsFlag(t, true)
	if testHandler == nil {
		t.Skip("database not available")
	}
	projectID := dbfx.Project(t, "private thread project", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	outsider := dbfx.User(t, "thread outsider", "thread-outsider-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, outsider, "admin")

	rec := httptest.NewRecorder()
	testHandler.resolveMmxThread(rec, threadResolveRequest(testWorkspaceID, projectID, outsider))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("outsider resolve private project thread = %d, want 404", rec.Code)
	}
}

func TestThreadPolicyValidation(t *testing.T) {
	setThreadsFlag(t, true)
	allowedAgentID := createHandlerTestAgent(t, "Thread Policy Agent", nil)
	f := newThreadFixture(t, "", []string{allowedAgentID})

	member := dbfx.User(t, "thread member", "thread-member-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, member, "member")

	call := func(userID string, ids []string) int {
		body := map[string]any{"allowed_agent_ids": ids}
		req := newRequest(http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/mmx/threads/"+f.threadID+"/policy", body)
		req = withURLParams(req, "id", testWorkspaceID, "threadId", f.threadID)
		req.Header.Set("X-User-ID", userID)
		rec := httptest.NewRecorder()
		testHandler.updateMmxThreadPolicy(rec, req)
		return rec.Code
	}

	if code := call(member, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin PUT policy = %d, want 403", code)
	}
	// A squad id is not an agent row: rejected even for the owner.
	var squadID string
	if err := testPool.QueryRow(context.Background(), `
		INSERT INTO squad (workspace_id, name, description, leader_id, creator_id)
		VALUES ($1, $2, '', $3, $4) RETURNING id
	`, testWorkspaceID, "Thread Policy Squad", allowedAgentID, testUserID).Scan(&squadID); err != nil {
		t.Fatalf("create squad: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM squad WHERE id = $1`, squadID)
	})
	if code := call(testUserID, []string{squadID}); code != http.StatusBadRequest {
		t.Fatalf("owner PUT squad id = %d, want 400", code)
	}
	if code := call(testUserID, []string{uuid.NewString()}); code != http.StatusBadRequest {
		t.Fatalf("owner PUT unknown id = %d, want 400", code)
	}
	archivedID := dbfx.Agent(t, "Thread Archived Agent", "", testutil.Cols{
		"archived_at": testutil.Raw("now()"),
	})
	if code := call(testUserID, []string{archivedID}); code != http.StatusBadRequest {
		t.Fatalf("owner PUT archived agent = %d, want 400", code)
	}
	if code := call(testUserID, []string{allowedAgentID}); code != http.StatusOK {
		t.Fatalf("owner PUT allowed agent = %d, want 200", code)
	}
	row, err := testHandler.Queries.GetMmxThreadByID(context.Background(), db.GetMmxThreadByIDParams{
		ID: util.MustParseUUID(f.threadID), WorkspaceID: util.MustParseUUID(testWorkspaceID),
	})
	if err != nil {
		t.Fatalf("reload thread: %v", err)
	}
	if len(row.AllowedAgentIds) != 1 || uuidToString(row.AllowedAgentIds[0]) != allowedAgentID {
		t.Fatalf("allowed_agent_ids = %v, want [%s]", row.AllowedAgentIds, allowedAgentID)
	}
}

func threadAgentMention(id string) string {
	return fmt.Sprintf("[@Agent](mention://agent/%s) please run", id)
}

func TestThreadTriggerGate(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	allowedID := createHandlerTestAgent(t, "Thread Allowed Agent", nil)
	otherID := createHandlerTestAgent(t, "Thread Other Agent", nil)
	f := newThreadFixture(t, "", []string{allowedID})

	member := dbfx.User(t, "thread gate member", "thread-gate-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, member, "member")

	ctx := context.Background()
	compute := func(content, actorType, actorID string) ([]commentAgentTrigger, []commentMentionTarget) {
		return testHandler.computeCommentAgentTriggers(ctx, f.issue, content, nil, actorType, actorID, commentTriggerComputeOptions{})
	}
	assertBlocked := func(name string, triggers []commentAgentTrigger, targets []commentMentionTarget) {
		t.Helper()
		if len(triggers) != 0 {
			t.Fatalf("%s: triggers = %d, want 0", name, len(triggers))
		}
		if len(targets) == 0 {
			t.Fatalf("%s: targets empty, want one blocked target", name)
		}
		for _, target := range targets {
			if target.ExecAgentID != "" || target.Status != DispatchBlocked || target.ReasonCode != ReasonInvocationNotAllowed {
				t.Fatalf("%s: target = %+v, want blocked invocation_not_allowed", name, target)
			}
		}
	}

	// Non-admin member mentioning an allowed agent: plain comment, no run.
	triggers, targets := compute(threadAgentMention(allowedID), "member", member)
	assertBlocked("non-admin member @allowed", triggers, targets)

	// Agent author mentioning an allowed agent: never triggers in Threads.
	triggers, targets = compute(threadAgentMention(allowedID), "agent", otherID)
	assertBlocked("agent @allowed", triggers, targets)

	// Owner mentioning a non-allowed agent: blocked.
	triggers, targets = compute(threadAgentMention(otherID), "member", testUserID)
	assertBlocked("owner @not-allowed", triggers, targets)

	// Owner mentioning an allowed agent: exactly one trigger.
	triggers, targets = compute(threadAgentMention(allowedID), "member", testUserID)
	if len(triggers) != 1 || uuidToString(triggers[0].Agent.ID) != allowedID {
		t.Fatalf("owner @allowed: triggers = %+v, want one for %s", triggers, allowedID)
	}
	if len(targets) != 1 || targets[0].ExecAgentID != allowedID {
		t.Fatalf("owner @allowed: targets = %+v, want exec agent set", targets)
	}

	// Owner @squad mention: always blocked (individuals only), even though
	// the squad leader is the allowed agent.
	var squadID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO squad (workspace_id, name, description, leader_id, creator_id)
		VALUES ($1, $2, '', $3, $4) RETURNING id
	`, testWorkspaceID, "Thread Gate Squad", allowedID, testUserID).Scan(&squadID); err != nil {
		t.Fatalf("create squad: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM squad WHERE id = $1`, squadID)
	})
	squadContent := fmt.Sprintf("[@Squad](mention://squad/%s) please run", squadID)
	triggers, targets = compute(squadContent, "member", testUserID)
	assertBlocked("owner @squad", triggers, targets)
}

func TestThreadTriggerGateRoleImplementingAgent(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	roleID := dbfx.Agent(t, "Thread Gate Role", "", testutil.Cols{"subtype": "role"})
	implID := createHandlerTestAgent(t, "Thread Role Agent", nil)
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent SET implements_role_id = $1 WHERE id = $2`, roleID, implID); err != nil {
		t.Fatalf("set implements_role_id: %v", err)
	}
	f := newThreadFixture(t, "", []string{roleID})

	triggers, _ := testHandler.computeCommentAgentTriggers(context.Background(), f.issue,
		threadAgentMention(implID), nil, "member", testUserID, commentTriggerComputeOptions{})
	if len(triggers) != 1 || uuidToString(triggers[0].Agent.ID) != implID {
		t.Fatalf("owner @role-implementing agent: triggers = %+v, want one for %s", triggers, implID)
	}
}

func TestThreadBackingIssueHiddenAndGuarded(t *testing.T) {
	setThreadsFlag(t, true)
	if testHandler == nil {
		t.Skip("database not available")
	}
	projectID := dbfx.Project(t, "thread hidden project", nil)
	f := newThreadFixture(t, projectID, nil)
	ctx := context.Background()
	wsUUID := util.MustParseUUID(testWorkspaceID)

	// sqlc list/count/stats surfaces exclude the backing issue.
	list, err := testHandler.Queries.ListIssues(ctx, db.ListIssuesParams{
		WorkspaceID: wsUUID,
		ProjectID:   util.MustParseUUID(projectID),
		Limit:       100,
	})
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	for _, issue := range list {
		if uuidToString(issue.ID) == f.issueID {
			t.Fatalf("ListIssues returned thread backing issue %s", f.issueID)
		}
	}
	count, err := testHandler.Queries.CountIssues(ctx, db.CountIssuesParams{
		WorkspaceID: wsUUID,
		ProjectID:   util.MustParseUUID(projectID),
	})
	if err != nil {
		t.Fatalf("CountIssues: %v", err)
	}
	// The fixture may share the project with seeded rows; assert the
	// backing issue is not the source of a phantom count by comparing
	// against stats which must also exclude it.
	stats, err := testHandler.Queries.GetProjectIssueStats(ctx, db.GetProjectIssueStatsParams{
		WorkspaceID:         wsUUID,
		ProjectIds:          []pgtype.UUID{util.MustParseUUID(projectID)},
		TerminalStatusKeys:  []string{"done", "cancelled"},
		CompletedStatusKeys: []string{"done"},
		StartedStatusKeys:   []string{"in_progress"},
	})
	if err != nil {
		t.Fatalf("GetProjectIssueStats: %v", err)
	}
	for _, row := range stats {
		if uuidToString(row.ProjectID) == projectID && int(count) > 0 && row.TotalCount > count {
			t.Fatalf("stats total %d exceeds CountIssues %d; thread issue leaked into one surface", row.TotalCount, count)
		}
	}

	// Update/Delete guards refuse mutations on the backing issue.
	updateReq := newRequest(http.MethodPatch, "/api/issues/"+f.issueID, map[string]any{"title": "renamed"})
	updateReq = withURLParam(updateReq, "id", f.issueID)
	updateReq.Header.Set("X-User-ID", testUserID)
	rec := httptest.NewRecorder()
	testHandler.UpdateIssue(rec, updateReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("UpdateIssue thread backing = %d, want 403", rec.Code)
	}

	deleteReq := newRequest(http.MethodDelete, "/api/issues/"+f.issueID, nil)
	deleteReq = withURLParam(deleteReq, "id", f.issueID)
	deleteReq.Header.Set("X-User-ID", testUserID)
	rec = httptest.NewRecorder()
	testHandler.DeleteIssue(rec, deleteReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("DeleteIssue thread backing = %d, want 403", rec.Code)
	}
}

func TestThreadListHidesPrivateProjectThreads(t *testing.T) {
	setThreadsFlag(t, true)
	if testHandler == nil {
		t.Skip("database not available")
	}
	projectID := dbfx.Project(t, "private listed thread", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})
	f := newThreadFixture(t, projectID, nil)
	outsider := dbfx.User(t, "thread list outsider", "thread-list-"+uuid.NewString()+"@example.test")
	dbfx.Member(t, testWorkspaceID, outsider, "admin")

	rec := httptest.NewRecorder()
	testHandler.listMmxThreads(rec, threadResolveRequest(testWorkspaceID, "", outsider))
	if rec.Code != http.StatusOK {
		t.Fatalf("list threads = %d, want 200", rec.Code)
	}
	var resp struct {
		Threads []mmxThreadResponse `json:"threads"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode thread list: %v", err)
	}
	for _, thread := range resp.Threads {
		if thread.IssueID == f.issueID {
			t.Fatalf("outsider list includes private project thread %s", f.issueID)
		}
	}
}
