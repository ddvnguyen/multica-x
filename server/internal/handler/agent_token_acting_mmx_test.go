package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-1195: a mag_ token may act for its creator only when BOTH locks hold (the
// token's act_for_creator switch and the request's Owner mark). Every test goes
// through the real auth middleware.

type tokenActingFixture struct {
	role    roleRunFixture
	agentID string
}

func tokenActingSetup(t *testing.T) tokenActingFixture {
	t.Helper()
	fix := setupRoleRun(t, 99, false)
	// A member-scoped Role: only a real human behind the request passes its
	// rule, which is what these tests pin. A public_to workspace Role also
	// admits unattributed agents (M-1247, TestActingTokenUnmarkedWorkspaceRole).
	dbfx.Exec(t, `UPDATE agent SET permission_mode='public_to' WHERE id=$1`, fix.roleID)
	dbfx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, 'member', $2) ON CONFLICT DO NOTHING`, fix.roleID, testUserID)
	agentID := createHandlerTestAgent(t, roleTestName("m1195-connector"), []byte(`{}`))
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM agent_token_acting_record WHERE agent_token_id IN (SELECT id FROM agent_token WHERE agent_id=$1)`, agentID)
		_, _ = testPool.Exec(ctx, `DELETE FROM agent_task_queue WHERE agent_id=$1`, fix.roleID)
		_, _ = testPool.Exec(ctx, `DELETE FROM agent_token WHERE agent_id=$1`, agentID)
	})
	return tokenActingFixture{role: fix, agentID: agentID}
}

func (f tokenActingFixture) token(t *testing.T, actForCreator bool) string {
	t.Helper()
	raw := mintTestAgentToken(t, f.agentID)
	dbfx.Exec(t, `UPDATE agent_token SET act_for_creator=$2 WHERE id=$1`, tokenRowID(t, raw), actForCreator)
	return raw
}

// agentIssue is an unassigned issue authored by the connector agent, the shape
// mmx-mcp creates: no human stands behind the issue itself.
func (f tokenActingFixture) agentIssue(t *testing.T, cols testutil.Cols) string {
	t.Helper()
	all := testutil.Cols{"status": "todo", "creator_type": "agent", "creator_id": f.agentID}
	for k, v := range cols {
		all[k] = v
	}
	id := dbfx.Issue(t, "M-1195 "+roleTestName(""), all)
	deleteTasksForIssue(t, id)
	return id
}

func (f tokenActingFixture) call(t *testing.T, h http.HandlerFunc, method, path, id, token string, mark bool, body any, extra map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	if mark {
		req.Header.Set("X-MMX-Owner-Request", "1")
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	if id != "" {
		req = withURLParam(req, "id", id)
	}
	w := httptest.NewRecorder()
	middleware.Auth(testHandler.Queries, nil, nil, nil)(h).ServeHTTP(w, req)
	return w
}

func (f tokenActingFixture) assign(t *testing.T, issueID, token string, mark bool, extra map[string]string) *IssueRunOutcome {
	t.Helper()
	w := f.call(t, testHandler.UpdateIssue, "PUT", "/api/issues/"+issueID, issueID, token, mark,
		map[string]any{"assignee_type": "agent", "assignee_id": f.role.roleID}, extra)
	if w.Code != http.StatusOK {
		t.Fatalf("assign = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		RunOutcome *IssueRunOutcome `json:"run_outcome"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.RunOutcome == nil {
		t.Fatalf("assign returned no run_outcome: %s", w.Body.String())
	}
	return resp.RunOutcome
}

// assignRefused is an assignment the Role's own rule rejects at the write
// boundary.
func (f tokenActingFixture) assignRefused(t *testing.T, issueID, token string, mark bool, extra map[string]string) {
	t.Helper()
	w := f.call(t, testHandler.UpdateIssue, "PUT", "/api/issues/"+issueID, issueID, token, mark,
		map[string]any{"assignee_type": "agent", "assignee_id": f.role.roleID}, extra)
	if w.Code != http.StatusForbidden {
		t.Errorf("assign = %d, want 403: %s", w.Code, w.Body.String())
	}
}

func tokenActingTaskCount(t *testing.T, issueID, originator string) int {
	t.Helper()
	var n int
	q := `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1`
	args := []any{issueID}
	if originator != "" {
		q += ` AND originator_user_id=$2`
		args = append(args, originator)
	}
	if err := testPool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("count tasks: %v", err)
	}
	return n
}

func tokenActingRecordCount(t *testing.T, issueID string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM agent_token_acting_record WHERE issue_id=$1`, issueID).Scan(&n); err != nil {
		t.Fatalf("count records: %v", err)
	}
	return n
}

func TestActingTokenAssignStartsRoleRunForOwner(t *testing.T) {
	f := tokenActingSetup(t)
	issueID := f.agentIssue(t, nil)
	out := f.assign(t, issueID, f.token(t, true), true, nil)
	if out.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued", out)
	}
	if n := tokenActingTaskCount(t, issueID, testUserID); n != 1 {
		t.Fatalf("owner-attributed tasks = %d, want 1", n)
	}
	if n := tokenActingRecordCount(t, issueID); n != 1 {
		t.Fatalf("acting records = %d, want 1", n)
	}
}

func TestActingTokenAssignRefused(t *testing.T) {
	f := tokenActingSetup(t)
	approved, plain := f.token(t, true), f.token(t, false)
	for name, tc := range map[string]struct {
		token string
		mark  bool
		extra map[string]string
	}{
		"approved token without mark": {approved, false, nil},
		"mark on unapproved token":    {plain, true, nil},
		"forged acting header":        {plain, false, map[string]string{"X-MMX-Acting-For-User-ID": testUserID}},
	} {
		t.Run(name, func(t *testing.T) {
			issueID := f.agentIssue(t, nil)
			f.assignRefused(t, issueID, tc.token, tc.mark, tc.extra)
			if n := tokenActingTaskCount(t, issueID, ""); n != 0 {
				t.Errorf("tasks = %d, want 0", n)
			}
			if n := tokenActingRecordCount(t, issueID); n != 0 {
				t.Errorf("acting records = %d, want 0", n)
			}
		})
	}
}

// The switch is only as good as the creator's CURRENT role.
func TestActingTokenRefusedAfterCreatorLosesOwnerRole(t *testing.T) {
	f := tokenActingSetup(t)
	token := f.token(t, true)
	issueID := f.agentIssue(t, nil)
	dbfx.Exec(t, `UPDATE member SET role='admin' WHERE workspace_id=$1 AND user_id=$2`, testWorkspaceID, testUserID)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE member SET role='owner' WHERE workspace_id=$1 AND user_id=$2`, testWorkspaceID, testUserID)
	})
	f.assignRefused(t, issueID, token, true, nil)
	if n := tokenActingTaskCount(t, issueID, testUserID); n != 0 {
		t.Fatalf("owner-attributed tasks = %d, want 0", n)
	}
}

func TestActingTokenMention(t *testing.T) {
	f := tokenActingSetup(t)
	mention := map[string]any{"content": "[@Role](mention://agent/" + f.role.roleID + ") please run"}
	for name, tc := range map[string]struct {
		approved bool
		tasks    int
	}{"approved": {true, 1}, "unapproved": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			issueID := f.agentIssue(t, nil)
			w := f.call(t, testHandler.CreateComment, "POST", "/api/issues/"+issueID+"/comments", issueID, f.token(t, tc.approved), true, mention, nil)
			if w.Code != http.StatusCreated {
				t.Fatalf("comment = %d: %s", w.Code, w.Body.String())
			}
			if n := tokenActingTaskCount(t, issueID, ""); n != tc.tasks {
				t.Errorf("tasks = %d, want %d: %s", n, tc.tasks, w.Body.String())
			}
			if n := tokenActingRecordCount(t, issueID); n != tc.tasks {
				t.Errorf("acting records = %d, want %d", n, tc.tasks)
			}
			if !tc.approved && !bytes.Contains(w.Body.Bytes(), []byte(ReasonInvocationNotAllowed)) {
				t.Errorf("refused mention does not say invocation_not_allowed: %s", w.Body.String())
			}
		})
	}
}

func TestActingTokenCreateIssueReportsRun(t *testing.T) {
	f := tokenActingSetup(t)
	w := f.call(t, testHandler.CreateIssue, "POST", "/api/issues?workspace_id="+testWorkspaceID, "", f.token(t, true), true, map[string]any{
		"title": "M-1195 create " + roleTestName(""), "status": "todo", "assignee_type": "agent", "assignee_id": f.role.roleID,
	}, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", w.Code, w.Body.String())
	}
	var created IssueResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	deleteTasksForIssue(t, created.ID)
	if created.RunOutcome == nil || created.RunOutcome.Status != DispatchQueued {
		t.Errorf("run_outcome = %+v, want queued: %s", created.RunOutcome, w.Body.String())
	}
	if n := tokenActingTaskCount(t, created.ID, testUserID); n != 1 {
		t.Errorf("owner-attributed tasks = %d, want 1", n)
	}
	if n := tokenActingRecordCount(t, created.ID); n != 1 {
		t.Errorf("acting records = %d, want 1", n)
	}
}

// A refused create must say so, not stay silent (acceptance criterion 4).
func TestActingTokenRefusedCreateReportsRun(t *testing.T) {
	f := tokenActingSetup(t)
	w := f.call(t, testHandler.CreateIssue, "POST", "/api/issues?workspace_id="+testWorkspaceID, "", f.token(t, false), true, map[string]any{
		"title": "M-1195 refused create " + roleTestName(""), "status": "todo", "assignee_type": "agent", "assignee_id": f.role.roleID,
	}, nil)
	t.Logf("refused create = %d: %s", w.Code, w.Body.String())
	if w.Code == http.StatusCreated {
		var created IssueResponse
		if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
			t.Fatalf("decode: %v", err)
		}
		deleteTasksForIssue(t, created.ID)
		if created.RunOutcome == nil || created.RunOutcome.Status != DispatchBlocked {
			t.Errorf("run_outcome = %+v, want blocked", created.RunOutcome)
		}
	}
}

func TestActingTokenRerun(t *testing.T) {
	f := tokenActingSetup(t)
	issueID := f.agentIssue(t, nil)
	token := f.token(t, true)
	f.assign(t, issueID, token, true, nil)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='failed', completed_at=now() WHERE issue_id=$1`, issueID)
	w := f.call(t, testHandler.RerunIssue, "POST", "/api/issues/"+issueID+"/rerun", issueID, token, true, nil, nil)
	if w.Code >= 300 {
		t.Fatalf("rerun = %d: %s", w.Code, w.Body.String())
	}
	if n := tokenActingTaskCount(t, issueID, testUserID); n != 2 {
		t.Errorf("owner-attributed tasks = %d, want 2", n)
	}
	if n := tokenActingRecordCount(t, issueID); n != 2 {
		t.Errorf("acting records = %d, want 2 (assign + rerun)", n)
	}
}

// Only a workspace owner, signed in as a person, can turn the switch on.
func TestActForCreatorMintNeedsOwner(t *testing.T) {
	f := tokenActingSetup(t)
	mint := func() int {
		w := httptest.NewRecorder()
		testHandler.CreateAgentToken(w, tokenRequest("POST", f.agentID, map[string]any{"name": "acting", "act_for_creator": true}))
		return w.Code
	}
	if code := mint(); code != http.StatusCreated {
		t.Fatalf("owner mint = %d, want 201", code)
	}
	dbfx.Exec(t, `UPDATE member SET role='admin' WHERE workspace_id=$1 AND user_id=$2`, testWorkspaceID, testUserID)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `UPDATE member SET role='owner' WHERE workspace_id=$1 AND user_id=$2`, testWorkspaceID, testUserID)
	})
	if code := mint(); code != http.StatusForbidden {
		t.Fatalf("admin mint = %d, want 403", code)
	}
}

// M-1247: a public_to workspace Role takes an unmarked mag_ token's assignment,
// but the run stays unattributed: no originator (so no owner MCP overlay) and
// no acting record.
func TestActingTokenUnmarkedWorkspaceRole(t *testing.T) {
	f := tokenActingSetup(t)
	dbfx.Exec(t, `UPDATE agent_invocation_target SET target_type='workspace', target_id=$2 WHERE agent_id=$1`, f.role.roleID, testWorkspaceID)
	issueID := f.agentIssue(t, nil)
	out := f.assign(t, issueID, f.token(t, false), false, nil)
	if out.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued", out)
	}
	if n := tokenActingTaskCount(t, issueID, ""); n != 1 {
		t.Fatalf("tasks = %d, want 1", n)
	}
	var unattributed bool
	dbfx.QueryRow(t, `SELECT originator_user_id IS NULL FROM agent_task_queue WHERE issue_id=$1`, issueID).Scan(&unattributed)
	if !unattributed {
		t.Error("an unmarked token's run must carry no originator")
	}
	if n := tokenActingRecordCount(t, issueID); n != 0 {
		t.Errorf("acting records = %d, want 0", n)
	}
}
