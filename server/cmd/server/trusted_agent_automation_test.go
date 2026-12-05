package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// trustedFixture is a workspace with an owner, an admin and a member, plus two
// further workspaces: one the owner also owns and one they do not belong to.
type trustedFixture struct {
	f                         *testutil.Fixture
	owner, admin, member      string
	ownerJWT, adminJWT        string
	memberJWT                 string
	workspace, other, foreign string
	runtime, daemon           string
}

func newTrustedFixture(t *testing.T) *trustedFixture {
	t.Helper()
	root := testutil.New(testPool, testWorkspaceID, testUserID)
	suffix := fmt.Sprint(time.Now().UnixNano())
	user := func(name string) (string, string) {
		email := fmt.Sprintf("trusted-%s-%s@multica.test", name, suffix)
		id := root.User(t, "trusted "+name, email)
		token, err := generateTestJWT(id, email, "trusted "+name)
		if err != nil {
			t.Fatalf("jwt: %v", err)
		}
		return id, token
	}
	x := &trustedFixture{}
	x.owner, x.ownerJWT = user("owner")
	x.admin, x.adminJWT = user("admin")
	x.member, x.memberJWT = user("member")
	workspace := func(name string) string {
		return root.Workspace(t, "trusted "+name, "trusted-"+name+"-"+suffix)
	}
	x.workspace, x.other, x.foreign = workspace("a"), workspace("b"), workspace("c")
	root.Member(t, x.workspace, x.owner, "owner")
	root.Member(t, x.workspace, x.admin, "admin")
	root.Member(t, x.workspace, x.member, "member")
	root.Member(t, x.other, x.owner, "owner")
	root.Member(t, x.foreign, testUserID, "owner")
	x.f = testutil.New(testPool, x.workspace, x.owner)
	x.runtime = x.f.Runtime(t, "trusted-runtime")
	// Runtime profiles are bound to a registered local machine.
	x.daemon = uuid.NewString()
	x.f.Runtime(t, "trusted-machine", testutil.Cols{"daemon_id": x.daemon, "runtime_mode": "local"})
	return x
}

type trustedRun struct {
	adminOptIn, crossOptIn bool
	originator             string
	source                 string
	delegatedFrom          string
}

// token creates an agent with run's opt-ins, a running task attributed as run
// says, and a task token bound to the fixture workspace.
func (x *trustedFixture) token(t *testing.T, run trustedRun) (token, taskID string) {
	t.Helper()
	agentID := x.f.Agent(t, "trusted-agent-"+uuid.NewString(), x.runtime, testutil.Cols{
		"allow_human_triggered_admin": run.adminOptIn,
		"allow_cross_workspace":       run.crossOptIn,
	})
	cols := testutil.Cols{"runtime_id": x.runtime, "status": "running", "originator_source": run.source}
	if run.originator != "" {
		cols["originator_user_id"] = run.originator
		cols["accountable_user_id"] = run.originator
	}
	if run.delegatedFrom != "" {
		cols["delegated_from_task_id"] = run.delegatedFrom
	}
	taskID = x.f.Task(t, agentID, cols)
	token = "mat_test_trusted_" + uuid.NewString()
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour')
	`, auth.HashToken(token), taskID, agentID, x.workspace, x.owner); err != nil {
		t.Fatalf("mint task token: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, auth.HashToken(token))
	})
	return token, taskID
}

func trustedCall(t *testing.T, token, method, path string, body any, headers ...string) (int, string) {
	t.Helper()
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, testServer.URL+path, payload)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func wantStatus(t *testing.T, want int, token, method, path string, body any, headers ...string) string {
	t.Helper()
	got, raw := trustedCall(t, token, method, path, body, headers...)
	if got != want {
		t.Fatalf("%s %s = %d, want %d (body %s)", method, path, got, want, raw)
	}
	return raw
}

func responseID(t *testing.T, raw string) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out.ID == "" {
		t.Fatalf("response has no id: %s", raw)
	}
	return out.ID
}

type guardedRequest struct {
	name, method, path string
	body               any
}

// curatedRequests is one request per kind of route a trusted run may use.
func (x *trustedFixture) curatedRequests(t *testing.T) []guardedRequest {
	t.Helper()
	ws := "/api/workspaces/" + x.workspace
	target := x.f.Agent(t, "trusted-target-"+uuid.NewString(), x.runtime)
	issue := x.f.Issue(t, "trusted environments")
	env := "/api/issues/" + issue + "/environments/"
	return []guardedRequest{
		{"workspace settings", "PATCH", ws, map[string]any{"description": "changed"}},
		{"mcp server", "POST", ws + "/mcp-servers", mcpServerBody()},
		{"runtime profile", "POST", ws + "/runtime-profiles", x.runtimeProfileBody()},
		{"agent config", "PUT", "/api/agents/" + target, map[string]any{"mcp_config": map[string]any{"mcpServers": map[string]any{}}}},
		{"agent permission", "PUT", "/api/agents/" + target, map[string]any{"permission_mode": "public_to", "invocation_targets": []map[string]any{{"target_type": "workspace"}}}},
		{"agent model", "PUT", "/api/agents/" + target, map[string]any{"model": "another-model"}},
		{"environment start", "POST", env + "start", map[string]any{"task_id": uuid.NewString(), "repo": "r", "name": "n"}},
		{"environment stop", "POST", env + uuid.NewString() + "/stop", nil},
		{"environment restart", "POST", env + uuid.NewString() + "/restart", nil},
	}
}

func mcpServerBody() map[string]any {
	return map[string]any{"name": "s" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12], "config": map[string]any{"type": "http", "url": "https://example.com/mcp"}}
}

func (x *trustedFixture) runtimeProfileBody() map[string]any {
	return map[string]any{"daemon_id": x.daemon, "display_name": "p-" + uuid.NewString(), "protocol_family": "claude", "command_name": "claude"}
}

// A trusted run a person prompted gets past every curated route. The
// environment requests name nothing that exists, so 404 shows they were let in.
func TestTrustedAgentCuratedRoutes(t *testing.T) {
	x := newTrustedFixture(t)
	token, rootTask := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
	for _, req := range x.curatedRequests(t) {
		t.Run(req.name, func(t *testing.T) {
			status, raw := trustedCall(t, token, req.method, req.path, req.body)
			want := status >= 200 && status < 300
			if strings.HasPrefix(req.name, "environment") {
				want = status == http.StatusNotFound
			}
			if !want {
				t.Fatalf("%s %s = %d (body %s)", req.method, req.path, status, raw)
			}
		})
	}

	t.Run("mcp server and runtime profile edits", func(t *testing.T) {
		ws := "/api/workspaces/" + x.workspace
		server := responseID(t, wantStatus(t, 201, token, "POST", ws+"/mcp-servers", mcpServerBody()))
		wantStatus(t, 200, token, "PUT", ws+"/mcp-servers/"+server, mcpServerBody())
		wantStatus(t, 204, token, "DELETE", ws+"/mcp-servers/"+server, nil)
		profile := responseID(t, wantStatus(t, 201, token, "POST", ws+"/runtime-profiles", x.runtimeProfileBody()))
		wantStatus(t, 200, token, "PATCH", ws+"/runtime-profiles/"+profile, map[string]any{"display_name": "renamed"})
		wantStatus(t, 204, token, "DELETE", ws+"/runtime-profiles/"+profile, nil)
		wantStatus(t, 200, token, "PUT", ws, map[string]any{"description": "replaced"})
	})

	t.Run("run delegated from a prompted run", func(t *testing.T) {
		delegated, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "delegation", delegatedFrom: rootTask})
		wantStatus(t, 200, delegated, "PATCH", "/api/workspaces/"+x.workspace, map[string]any{"description": "delegated"})
	})
}

func TestTrustedAgentRefusals(t *testing.T) {
	x := newTrustedFixture(t)
	_, armedRoot := x.token(t, trustedRun{originator: x.owner, source: "trigger_owner"})
	cases := []struct {
		name string
		run  trustedRun
	}{
		{"agent did not opt in", trustedRun{originator: x.owner, source: "direct_human"}},
		{"only the cross-workspace opt-in", trustedRun{crossOptIn: true, originator: x.owner, source: "direct_human"}},
		{"no human originator", trustedRun{adminOptIn: true, source: "unattributed"}},
		{"armed trigger", trustedRun{adminOptIn: true, originator: x.owner, source: "trigger_owner"}},
		{"delegated from an armed trigger", trustedRun{adminOptIn: true, originator: x.owner, source: "delegation", delegatedFrom: armedRoot}},
		{"prompted by a plain member", trustedRun{adminOptIn: true, originator: x.member, source: "direct_human"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token, _ := x.token(t, tc.run)
			for _, req := range x.curatedRequests(t) {
				// A model change is open to any run that may edit the agent.
				if req.name == "agent model" {
					continue
				}
				wantStatus(t, http.StatusForbidden, token, req.method, req.path, req.body)
			}
		})
	}
}

// Membership, credentials, billing, code-host connections and workspace
// deletion stay human-only for a run with both opt-ins.
func TestTrustedAgentHumanOnlyFloor(t *testing.T) {
	x := newTrustedFixture(t)
	token, _ := x.token(t, trustedRun{adminOptIn: true, crossOptIn: true, originator: x.owner, source: "direct_human"})
	var memberID string
	if err := testPool.QueryRow(context.Background(),
		`SELECT id::text FROM member WHERE workspace_id = $1 AND user_id = $2`, x.workspace, x.member,
	).Scan(&memberID); err != nil {
		t.Fatalf("load member: %v", err)
	}
	for _, workspaceID := range []string{x.workspace, x.other} {
		ws := "/api/workspaces/" + workspaceID
		for _, req := range []guardedRequest{
			{"delete workspace", "DELETE", ws, nil},
			{"leave", "POST", ws + "/leave", nil},
			{"invite", "POST", ws + "/members", map[string]any{"email": "someone@multica.test", "role": "admin"}},
			{"role change", "PATCH", ws + "/members/" + memberID, map[string]any{"role": "owner"}},
			{"remove member", "DELETE", ws + "/members/" + memberID, nil},
			{"share link", "POST", ws + "/share-links", map[string]any{}},
			{"code host", "POST", ws + "/vcs/connections", map[string]any{}},
			{"mint token", "POST", "/api/tokens", map[string]any{"name": "x"}},
			{"list tokens", "GET", "/api/tokens", nil},
			{"billing", "GET", "/api/cloud-billing/balance", nil},
		} {
			t.Run(req.name, func(t *testing.T) {
				wantStatus(t, http.StatusForbidden, token, req.method, req.path, req.body)
			})
		}
	}
}

func TestTrustedAutomationFlagsAreOwnerOnly(t *testing.T) {
	x := newTrustedFixture(t)
	token, _ := x.token(t, trustedRun{adminOptIn: true, crossOptIn: true, originator: x.owner, source: "direct_human"})
	// Owned by the plain member, so that only the flag rule can refuse them.
	memberAgent := x.f.Agent(t, "trusted-member-agent", x.f.Runtime(t, "trusted-member-runtime", testutil.Cols{"owner_id": x.member}), testutil.Cols{"owner_id": x.member})
	path := "/api/agents/" + memberAgent
	headers := []string{"X-Workspace-ID", x.workspace}
	flags := func() (bool, bool) {
		var admin, cross bool
		if err := testPool.QueryRow(context.Background(),
			`SELECT allow_human_triggered_admin, allow_cross_workspace FROM agent WHERE id = $1`, memberAgent,
		).Scan(&admin, &cross); err != nil {
			t.Fatalf("load flags: %v", err)
		}
		return admin, cross
	}
	for _, field := range []string{"allow_human_triggered_admin", "allow_cross_workspace", "Allow_Cross_Workspace"} {
		for _, value := range []any{true, false, nil} {
			body := map[string]any{field: value}
			wantStatus(t, http.StatusForbidden, token, "PUT", path, body)
			wantStatus(t, http.StatusForbidden, x.adminJWT, "PUT", path, body, headers...)
			wantStatus(t, http.StatusForbidden, x.memberJWT, "PUT", path, body, headers...)
		}
	}
	if admin, cross := flags(); admin || cross {
		t.Fatalf("flags = %v, %v after refused updates", admin, cross)
	}

	raw := wantStatus(t, 200, x.ownerJWT, "PUT", path, map[string]any{"allow_human_triggered_admin": true, "allow_cross_workspace": true}, headers...)
	if !strings.Contains(raw, `"allow_human_triggered_admin":true`) || !strings.Contains(raw, `"allow_cross_workspace":true`) {
		t.Fatalf("response does not report the flags: %s", raw)
	}
	wantStatus(t, 200, x.ownerJWT, "PUT", path, map[string]any{"description": "unrelated"}, headers...)
	if admin, cross := flags(); !admin || !cross {
		t.Fatalf("flags = %v, %v, want both kept by an unrelated update", admin, cross)
	}
	wantStatus(t, 200, x.ownerJWT, "PUT", path, map[string]any{"allow_cross_workspace": false}, headers...)
	if admin, cross := flags(); !admin || cross {
		t.Fatalf("flags = %v, %v, want only cross-workspace off", admin, cross)
	}
}

func TestTrustedAgentCrossWorkspace(t *testing.T) {
	x := newTrustedFixture(t)
	both := trustedRun{adminOptIn: true, crossOptIn: true, originator: x.owner, source: "direct_human"}
	token, _ := x.token(t, both)
	other := "/api/workspaces/" + x.other

	wantStatus(t, 200, token, "GET", "/api/projects", nil, "X-Workspace-ID", x.other)
	wantStatus(t, 200, token, "GET", "/api/projects?workspace_id="+x.other, nil)
	wantStatus(t, 200, token, "GET", other, nil)
	wantStatus(t, 200, token, "PATCH", other, map[string]any{"description": "from another workspace"})
	issue := responseID(t, wantStatus(t, 201, token, "POST", "/api/issues", map[string]any{"title": "filed across workspaces"}, "X-Workspace-ID", x.other))
	t.Cleanup(func() { cleanupTestIssue(t, issue) })
	wantStatus(t, 201, token, "POST", "/api/issues/"+issue+"/comments", map[string]any{"content": "commented across workspaces"}, "X-Workspace-ID", x.other)
	var workspaceID string
	if err := testPool.QueryRow(context.Background(), `SELECT workspace_id::text FROM issue WHERE id = $1`, issue).Scan(&workspaceID); err != nil || workspaceID != x.other {
		t.Fatalf("issue workspace = %q (%v), want %q", workspaceID, err, x.other)
	}

	// Conflicting selectors, and a URL that disagrees with a selector.
	wantStatus(t, 403, token, "GET", "/api/projects?workspace_id="+x.other, nil, "X-Workspace-ID", x.workspace)
	wantStatus(t, 403, token, "GET", other, nil, "X-Workspace-ID", x.workspace)
	// A workspace someone behind the run does not belong to.
	wantStatus(t, 403, token, "GET", "/api/projects", nil, "X-Workspace-ID", x.foreign)
	wantStatus(t, 403, token, "GET", "/api/workspaces/"+x.foreign, nil)
	byAdmin, _ := x.token(t, trustedRun{adminOptIn: true, crossOptIn: true, originator: x.admin, source: "direct_human"})
	wantStatus(t, 403, byAdmin, "GET", other, nil)

	for name, run := range map[string]trustedRun{
		"agent did not opt in": {adminOptIn: true, originator: x.owner, source: "direct_human"},
		"no human originator":  {adminOptIn: true, crossOptIn: true, source: "unattributed"},
		"armed trigger":        {adminOptIn: true, crossOptIn: true, originator: x.owner, source: "trigger_owner"},
	} {
		t.Run(name, func(t *testing.T) {
			refused, _ := x.token(t, run)
			wantStatus(t, 403, refused, "GET", "/api/projects", nil, "X-Workspace-ID", x.other)
			wantStatus(t, 403, refused, "GET", other, nil)
		})
	}

	// Crossing does not by itself allow administering the target.
	crossOnly, _ := x.token(t, trustedRun{crossOptIn: true, originator: x.owner, source: "direct_human"})
	wantStatus(t, 200, crossOnly, "GET", other, nil)
	wantStatus(t, 403, crossOnly, "PATCH", other, map[string]any{"description": "no"})
}

// tokenForAgent mints a task token for an agent that already exists: it creates
// one running task attributed as run says and binds a fresh token to it.
func (x *trustedFixture) tokenForAgent(t *testing.T, agentID string, run trustedRun) (token, taskID string) {
	t.Helper()
	cols := testutil.Cols{"runtime_id": x.runtime, "status": "running", "originator_source": run.source}
	if run.originator != "" {
		cols["originator_user_id"] = run.originator
		cols["accountable_user_id"] = run.originator
	}
	if run.delegatedFrom != "" {
		cols["delegated_from_task_id"] = run.delegatedFrom
	}
	taskID = x.f.Task(t, agentID, cols)
	token = "mat_test_trusted_" + uuid.NewString()
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at)
		VALUES ($1, $2, $3, $4, $5, now() + interval '1 hour')
	`, auth.HashToken(token), taskID, agentID, x.workspace, x.owner); err != nil {
		t.Fatalf("mint task token: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM task_token WHERE token_hash = $1`, auth.HashToken(token))
	})
	return token, taskID
}

// latestRunSource returns the source label of the newest run of agent, and the
// issue it was enqueued for when it has one.
func latestRunSource(t *testing.T, agentID string) (source, issueID string) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `
		SELECT originator_source, COALESCE(issue_id::text, '')
		FROM agent_task_queue WHERE agent_id = $1 ORDER BY id DESC LIMIT 1
	`, agentID).Scan(&source, &issueID); err != nil {
		t.Fatalf("load newest run: %v", err)
	}
	return source, issueID
}

// M-752 acceptance: a run enqueued with a machine task credential is agent_run
// on every route an agent can reach, while the same route called by a person
// keeps direct_human. The choke point covers the remaining enqueue paths, so a
// regression here is a regression of the whole family.
func TestAgentRunEnqueueIsNotHumanPrompted(t *testing.T) {
	x := newTrustedFixture(t)
	ws := []string{"X-Workspace-ID", x.workspace}
	target := x.f.Agent(t, "enqueue-target-"+uuid.NewString(), x.runtime)
	machine, _ := x.tokenForAgent(t, target, trustedRun{originator: x.owner, source: "direct_human"})
	t.Cleanup(func() {
		ctx := context.Background()
		var issues []string
		if rows, err := testPool.Query(ctx, `SELECT DISTINCT issue_id::text FROM agent_task_queue WHERE agent_id = $1 AND issue_id IS NOT NULL`, target); err == nil {
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					issues = append(issues, id)
				}
			}
			rows.Close()
		}
		testPool.Exec(ctx, `DELETE FROM agent_task_queue WHERE agent_id = $1`, target)
		for _, id := range issues {
			cleanupTestIssue(t, id)
		}
	})

	t.Run("quick create by a run", func(t *testing.T) {
		wantStatus(t, http.StatusCreated, machine, "POST", "/api/issues/quick-create",
			map[string]any{"prompt": "machine quick create", "agent_id": target}, ws...)
		if got, _ := latestRunSource(t, target); got != "agent_run" {
			t.Fatalf("machine quick-create stamped %q, want agent_run", got)
		}
	})
	t.Run("quick create by a person", func(t *testing.T) {
		wantStatus(t, http.StatusCreated, x.ownerJWT, "POST", "/api/issues/quick-create",
			map[string]any{"prompt": "human quick create", "agent_id": target}, ws...)
		if got, _ := latestRunSource(t, target); got != "direct_human" {
			t.Fatalf("human quick-create stamped %q, want direct_human", got)
		}
	})
	t.Run("assign by a run", func(t *testing.T) {
		issue := x.f.Issue(t, "machine assign")
		wantStatus(t, http.StatusOK, machine, "PUT", "/api/issues/"+issue,
			map[string]any{"assignee_type": "agent", "assignee_id": target}, ws...)
		if got, _ := latestRunSource(t, target); got != "agent_run" {
			t.Fatalf("machine assign stamped %q, want agent_run", got)
		}
	})
	t.Run("assign by a person", func(t *testing.T) {
		issue := x.f.Issue(t, "human assign")
		wantStatus(t, http.StatusOK, x.ownerJWT, "PUT", "/api/issues/"+issue,
			map[string]any{"assignee_type": "agent", "assignee_id": target}, ws...)
		if got, _ := latestRunSource(t, target); got != "direct_human" {
			t.Fatalf("human assign stamped %q, want direct_human", got)
		}
	})
	t.Run("chat send by a run", func(t *testing.T) {
		session := x.f.ChatSession(t, target)
		wantStatus(t, http.StatusCreated, machine, "POST", "/api/chat/sessions/"+session+"/messages",
			map[string]any{"content": "machine chat turn"}, ws...)
		if got, _ := latestRunSource(t, target); got != "agent_run" {
			t.Fatalf("machine chat send stamped %q, want agent_run", got)
		}
	})
}

// M-752 acceptance: a non-trusted run holding an owner/admin cap is refused on
// a protected agent's whole update, a person and a trusted run are allowed, and
// an unprotected agent stays editable.
func TestAgentRunCannotChangeProtectedAgentInputs(t *testing.T) {
	x := newTrustedFixture(t)
	ws := []string{"X-Workspace-ID", x.workspace}
	protected := x.f.Agent(t, "protected-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	plain := x.f.Agent(t, "plain-"+uuid.NewString(), x.runtime)
	untrusted, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})
	trusted, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
	path := "/api/agents/" + protected

	for name, body := range map[string]map[string]any{
		"instructions":   {"instructions": "rewritten by a run"},
		"model":          {"model": "another-model"},
		"runtime config": {"runtime_config": map[string]any{}},
		"runtime":        {"runtime_id": x.runtime},
		"tiers":          {"tier_ids": []string{x.runtime}},
		"role":           {"role": "worker"},
	} {
		t.Run(name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, untrusted, "PUT", path, body, ws...)
		})
	}

	wantStatus(t, http.StatusOK, x.ownerJWT, "PUT", path, map[string]any{"instructions": "a person wrote this"}, ws...)
	wantStatus(t, http.StatusOK, trusted, "PUT", path, map[string]any{"instructions": "a trusted run wrote this"}, ws...)
	wantStatus(t, http.StatusOK, untrusted, "PUT", "/api/agents/"+plain, map[string]any{"instructions": "still allowed"}, ws...)
}

// M-752 R5: a skill bound to a protected agent is refused to a non-trusted run
// (content and files), allowed to a person and a trusted run, and a skill no
// protected agent uses stays open to the same run.
func TestAgentRunCannotChangeProtectedSkillContent(t *testing.T) {
	x := newTrustedFixture(t)
	ws := []string{"X-Workspace-ID", x.workspace}
	protected := x.f.Agent(t, "skill-protected-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_cross_workspace": true})
	skill := x.f.Insert(t, "skill", testutil.Cols{"workspace_id": x.workspace, "name": "protected-skill-" + uuid.NewString(), "content": "original", "created_by": x.owner})
	x.f.Exec(t, `INSERT INTO agent_skill (agent_id, skill_id, enabled) VALUES ($1, $2, TRUE)`, protected, skill)
	free := x.f.Insert(t, "skill", testutil.Cols{"workspace_id": x.workspace, "name": "free-skill-" + uuid.NewString(), "content": "original", "created_by": x.owner})
	untrusted, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})
	trusted, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})

	wantStatus(t, http.StatusForbidden, untrusted, "PUT", "/api/skills/"+skill, map[string]any{"content": "injected"}, ws...)
	wantStatus(t, http.StatusForbidden, untrusted, "PUT", "/api/skills/"+skill+"/files", map[string]any{"path": "notes.txt", "content": "injected"}, ws...)
	wantStatus(t, http.StatusOK, x.ownerJWT, "PUT", "/api/skills/"+skill, map[string]any{"content": "a person edited this"}, ws...)
	wantStatus(t, http.StatusOK, trusted, "PUT", "/api/skills/"+skill, map[string]any{"content": "a trusted run edited this"}, ws...)
	wantStatus(t, http.StatusOK, untrusted, "PUT", "/api/skills/"+free, map[string]any{"content": "no protected agent uses this"}, ws...)
}

// M-752 R6: squad instructions ride in the leader's prompt, and an autopilot's
// description is the task text of its prompted run, so a non-trusted run may
// not rewrite either while a protected agent is the leader or the target.
func TestAgentRunCannotRewriteProtectedSquadOrAutopilot(t *testing.T) {
	x := newTrustedFixture(t)
	ws := []string{"X-Workspace-ID", x.workspace}
	protected := x.f.Agent(t, "leader-protected-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	squad := x.f.Squad(t, "protected squad", protected)
	autopilot := x.f.Insert(t, "autopilot", testutil.Cols{
		"workspace_id": x.workspace, "title": "protected autopilot",
		"assignee_id": protected, "assignee_type": "agent", "execution_mode": "run_only",
		"status": "active", "created_by_type": "member", "created_by_id": x.owner,
	})
	untrusted, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	wantStatus(t, http.StatusForbidden, untrusted, "PUT", "/api/squads/"+squad, map[string]any{"instructions": "injected"}, ws...)
	wantStatus(t, http.StatusOK, x.ownerJWT, "PUT", "/api/squads/"+squad, map[string]any{"instructions": "a person wrote this"}, ws...)
	wantStatus(t, http.StatusForbidden, untrusted, "PATCH", "/api/autopilots/"+autopilot, map[string]any{"description": "injected"}, ws...)
	wantStatus(t, http.StatusOK, x.ownerJWT, "PATCH", "/api/autopilots/"+autopilot, map[string]any{"description": "a person wrote this"}, ws...)
}

// M-752 R3: a trusted agent's prompt cannot be reached by riding a delegation
// from a run whose own agent never opted in; a chain that only passes through
// opted-in agents still works.
func TestAgentRunCannotRideDelegationIntoATrustedAgent(t *testing.T) {
	x := newTrustedFixture(t)
	ws := []string{"X-Workspace-ID", x.workspace}
	_, plainRoot := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})
	riding, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "delegation", delegatedFrom: plainRoot})
	wantStatus(t, http.StatusForbidden, riding, "PATCH", "/api/workspaces/"+x.workspace, map[string]any{"description": "delegated"}, ws...)

	_, trustedRoot := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
	delegated, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "delegation", delegatedFrom: trustedRoot})
	wantStatus(t, http.StatusOK, delegated, "PATCH", "/api/workspaces/"+x.workspace, map[string]any{"description": "delegated"}, ws...)
}
