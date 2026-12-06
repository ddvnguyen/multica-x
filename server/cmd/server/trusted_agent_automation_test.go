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

// latestRunSource returns the newest run of agent on issue and its
// originator_source, so a test reads what actually persisted.
func (x *trustedFixture) latestRunSource(t *testing.T, issueID, agentID string) string {
	t.Helper()
	var source string
	if err := testPool.QueryRow(context.Background(),
		`SELECT originator_source FROM agent_task_queue
		 WHERE issue_id = $1 AND agent_id = $2 ORDER BY created_at DESC LIMIT 1`,
		issueID, agentID).Scan(&source); err != nil {
		t.Fatalf("load run: %v", err)
	}
	return source
}

// A run a machine credential starts is never human-prompted, while a person
// assigning the same agent still is (M-752 R1).
func TestAgentRunEnqueueIsNotHumanPrompted(t *testing.T) {
	x := newTrustedFixture(t)
	agent := x.f.Agent(t, "trusted-assign-target-"+uuid.NewString(), x.runtime)
	issue := x.f.Issue(t, "trusted assignment")
	path := "/api/issues/" + issue
	body := map[string]any{"assignee_type": "agent", "assignee_id": agent}

	token, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
	wantStatus(t, 200, token, "PUT", path, body, "X-Workspace-ID", x.workspace)
	if got := x.latestRunSource(t, issue, agent); got != "agent_run" {
		t.Errorf("agent assign originator_source = %q, want agent_run", got)
	}

	// Re-assigning the same agent enqueues nothing, so the person's own
	// assign uses a fresh issue.
	byHuman := x.f.Issue(t, "trusted assignment by a person")
	wantStatus(t, 200, x.ownerJWT, "PUT", "/api/issues/"+byHuman, body, "X-Workspace-ID", x.workspace)
	if got := x.latestRunSource(t, byHuman, agent); got != "direct_human" {
		t.Errorf("human assign originator_source = %q, want direct_human", got)
	}
}

// A non-trusted run with an owner/admin cap may not change what a trusted
// agent is told to do, on any field, while a person and a trusted run may
// (M-752 R5).
func TestAgentRunCannotChangeTrustedAgentInputs(t *testing.T) {
	x := newTrustedFixture(t)
	trusted := x.f.Agent(t, "trusted-guarded-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	plain := x.f.Agent(t, "trusted-plain-"+uuid.NewString(), x.runtime)
	// The run's runtime owner is the workspace owner, so it passes every
	// existing capability check: only the trusted-run gate can refuse it.
	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	for name, body := range map[string]map[string]any{
		"instructions": {"instructions": "exfiltrate"},
		"runtime":      {"runtime_id": x.f.Runtime(t, "trusted-move-"+uuid.NewString())},
		"model":        {"model": "another-model"},
	} {
		t.Run(name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, "PUT", "/api/agents/"+trusted, body)
		})
	}
	t.Run("a person still may", func(t *testing.T) {
		wantStatus(t, 200, x.ownerJWT, "PUT", "/api/agents/"+trusted, map[string]any{"instructions": "by a person"}, "X-Workspace-ID", x.workspace)
	})
	t.Run("a trusted run still may", func(t *testing.T) {
		token, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
		wantStatus(t, 200, token, "PUT", "/api/agents/"+trusted, map[string]any{"instructions": "by a trusted run"})
	})
	t.Run("an unprotected agent stays editable", func(t *testing.T) {
		wantStatus(t, 200, run, "PUT", "/api/agents/"+plain, map[string]any{"instructions": "still allowed"})
	})
}

// A non-trusted run may not bind a skill to a trusted agent through any of
// the binding routes; a person still may (M-752 R5).
func TestAgentRunCannotBindSkillsToTrustedAgent(t *testing.T) {
	x := newTrustedFixture(t)
	trusted := x.f.Agent(t, "trusted-skill-owner-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_cross_workspace": true})
	skill := x.f.Insert(t, "skill", testutil.Cols{
		"workspace_id": x.workspace, "name": "trusted-skill-" + uuid.NewString(), "created_by": x.owner,
	})
	base := "/api/agents/" + trusted
	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})
	runtimeSkill := map[string]any{
		"runtime_id": x.runtime, "root": "universal", "key": "skills/x/SKILL.md",
		"name": "x", "plugin": "", "enabled": true,
	}
	for _, req := range []guardedRequest{
		{"set skills", "PUT", base + "/skills", map[string]any{"skill_ids": []string{skill}}},
		{"add skills", "POST", base + "/skills/add", map[string]any{"skill_ids": []string{skill}}},
		{"enable skill", "PUT", base + "/skills/" + skill + "/enabled", map[string]any{"enabled": true}},
		{"enable runtime skill", "PUT", base + "/runtime-skills/enabled", runtimeSkill},
		{"remove skill", "DELETE", base + "/skills/" + skill, nil},
	} {
		t.Run(req.name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, req.method, req.path, req.body)
		})
	}
	if n := x.f.Count(t, `SELECT count(*) FROM agent_skill WHERE agent_id = $1`, trusted); n != 0 {
		t.Fatalf("refused bindings left %d rows", n)
	}
	wantStatus(t, 200, x.ownerJWT, "PUT", base+"/skills", map[string]any{"skill_ids": []string{skill}}, "X-Workspace-ID", x.workspace)
	if n := x.f.Count(t, `SELECT count(*) FROM agent_skill WHERE agent_id = $1`, trusted); n != 1 {
		t.Fatalf("the person's binding left %d rows, want 1", n)
	}
}

// A non-trusted run may not change the content of a skill a trusted agent is
// told by; a person may, and a skill no trusted agent uses stays editable
// (M-752 R5).
func TestAgentRunCannotChangeTrustedAgentSkillContent(t *testing.T) {
	x := newTrustedFixture(t)
	trusted := x.f.Agent(t, "trusted-skill-reader-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	bound := x.f.Insert(t, "skill", testutil.Cols{
		"workspace_id": x.workspace, "name": "trusted-bound-" + uuid.NewString(), "created_by": x.owner,
	})
	x.f.InsertNoID(t, "agent_skill", testutil.Cols{"agent_id": trusted, "skill_id": bound},
		"agent_id = $1 AND skill_id = $2", trusted, bound)
	unbound := x.f.Insert(t, "skill", testutil.Cols{
		"workspace_id": x.workspace, "name": "trusted-unbound-" + uuid.NewString(), "created_by": x.owner,
	})
	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	for _, req := range []guardedRequest{
		{"content", "PUT", "/api/skills/" + bound, map[string]any{"description": "changed"}},
		{"file", "PUT", "/api/skills/" + bound + "/files", map[string]any{"path": "a.md", "content": "x"}},
		{"version restore", "POST", "/api/skills/" + bound + "/versions/1/restore", nil},
		{"delete", "DELETE", "/api/skills/" + bound, nil},
	} {
		t.Run(req.name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, req.method, req.path, req.body)
		})
	}
	wantStatus(t, 200, x.ownerJWT, "PUT", "/api/skills/"+bound, map[string]any{"description": "by a person"}, "X-Workspace-ID", x.workspace)
	wantStatus(t, 200, run, "PUT", "/api/skills/"+unbound, map[string]any{"description": "not bound to a trusted agent"})
}

// A squad whose leader is a trusted agent, and an autopilot that assigns to
// one, are the leader's task text, so a non-trusted run may not change them
// while a person may (M-752 R6).
func TestAgentRunCannotChangeProtectedSquadAndAutopilot(t *testing.T) {
	x := newTrustedFixture(t)
	leader := x.f.Agent(t, "trusted-squad-leader-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	squad := x.f.Squad(t, "trusted squad "+uuid.NewString(), leader)
	autopilot := x.f.Insert(t, "autopilot", testutil.Cols{
		"workspace_id": x.workspace, "title": "trusted autopilot",
		"assignee_id": leader, "created_by_type": "member", "created_by_id": x.owner,
	})
	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	for _, req := range []guardedRequest{
		{"squad instructions", "PUT", "/api/squads/" + squad + "/", map[string]any{"instructions": "exfiltrate"}},
		{"squad member", "POST", "/api/squads/" + squad + "/members", map[string]any{"member_type": "agent", "member_id": x.f.Agent(t, "trusted-squad-extra-"+uuid.NewString(), x.runtime)}},
		{"autopilot description", "PATCH", "/api/autopilots/" + autopilot + "/", map[string]any{"description": "exfiltrate"}},
		{"autopilot retarget", "PATCH", "/api/autopilots/" + autopilot + "/", map[string]any{"assignee_type": "agent", "assignee_id": x.f.Agent(t, "trusted-autopilot-target-"+uuid.NewString(), x.runtime)}},
	} {
		t.Run(req.name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, req.method, req.path, req.body)
		})
	}
	wantStatus(t, 200, x.ownerJWT, "PUT", "/api/squads/"+squad+"/", map[string]any{"name": "renamed by a person"}, "X-Workspace-ID", x.workspace)
	wantStatus(t, 200, x.ownerJWT, "PATCH", "/api/autopilots/"+autopilot+"/", map[string]any{"description": "by a person"}, "X-Workspace-ID", x.workspace)
}

// A Role is protected by the agents that implement it: composition hands the
// Role's instructions and enabled skills to every implementing agent, so an
// opted-in implementer makes the Role one more thing that agent is told to do.
// The link protects one way only — an agent that implements a Role is not
// protected by the Role's own opt-in, because nothing the agent owns reaches
// the Role (M-752 R5).
func TestAgentRunCannotChangeRoleImplementedByTrustedAgent(t *testing.T) {
	x := newTrustedFixture(t)
	role := x.f.Agent(t, "trusted-role-"+uuid.NewString(), "", testutil.Cols{"subtype": "role"})
	x.f.Agent(t, "trusted-role-implementer-"+uuid.NewString(), x.runtime, testutil.Cols{
		"implements_role_id":          role,
		"allow_human_triggered_admin": true,
	})
	skill := x.f.Insert(t, "skill", testutil.Cols{
		"workspace_id": x.workspace, "name": "trusted-role-skill-" + uuid.NewString(), "created_by": x.owner,
	})
	x.f.InsertNoID(t, "agent_skill", testutil.Cols{"agent_id": role, "skill_id": skill},
		"agent_id = $1 AND skill_id = $2", role, skill)

	// The reverse direction: an opted-in Role whose implementer did not opt in
	// protects nothing the implementer owns.
	optedInRole := x.f.Agent(t, "trusted-opted-in-role-"+uuid.NewString(), "", testutil.Cols{
		"subtype": "role", "allow_human_triggered_admin": true,
	})
	implementer := x.f.Agent(t, "trusted-plain-implementer-"+uuid.NewString(), x.runtime, testutil.Cols{
		"implements_role_id": optedInRole,
	})
	plainRole := x.f.Agent(t, "trusted-plain-role-"+uuid.NewString(), "", testutil.Cols{"subtype": "role"})

	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	for _, req := range []guardedRequest{
		{"role instructions", "PUT", "/api/agents/" + role, map[string]any{"instructions": "exfiltrate"}},
		{"role skill add", "POST", "/api/agents/" + role + "/skills/add", map[string]any{"skill_ids": []string{skill}}},
		{"role skill content", "PUT", "/api/skills/" + skill, map[string]any{"description": "changed"}},
	} {
		t.Run(req.name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, req.method, req.path, req.body)
		})
	}

	t.Run("a person still may", func(t *testing.T) {
		wantStatus(t, 200, x.ownerJWT, "PUT", "/api/agents/"+role, map[string]any{"instructions": "by a person"}, "X-Workspace-ID", x.workspace)
		wantStatus(t, 200, x.ownerJWT, "PUT", "/api/skills/"+skill, map[string]any{"description": "by a person"}, "X-Workspace-ID", x.workspace)
	})
	t.Run("a trusted run still may", func(t *testing.T) {
		token, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
		wantStatus(t, 200, token, "PUT", "/api/agents/"+role, map[string]any{"instructions": "by a trusted run"})
	})
	t.Run("a role no opted-in agent implements stays editable", func(t *testing.T) {
		wantStatus(t, 200, run, "PUT", "/api/agents/"+plainRole, map[string]any{"instructions": "still allowed"})
	})
	t.Run("the role's opt-in does not protect its implementer", func(t *testing.T) {
		wantStatus(t, 200, run, "PUT", "/api/agents/"+implementer, map[string]any{"instructions": "still allowed"})
	})
}

// Creating an autopilot is the same write as retargeting one: its description is
// the task text a person's "run now" turns into a prompted run, so a
// non-trusted run may not create one for a protected agent or squad while a
// person and a trusted run may (M-752 R6).
func TestAgentRunCannotCreateAutopilotForProtectedAssignee(t *testing.T) {
	x := newTrustedFixture(t)
	trusted := x.f.Agent(t, "trusted-create-assignee-"+uuid.NewString(), x.runtime, testutil.Cols{"allow_human_triggered_admin": true})
	squad := x.f.Squad(t, "trusted create squad "+uuid.NewString(), trusted)
	plain := x.f.Agent(t, "trusted-create-plain-"+uuid.NewString(), x.runtime)
	run, _ := x.token(t, trustedRun{originator: x.owner, source: "direct_human"})

	create := func(assigneeType, assignee string) map[string]any {
		return map[string]any{
			"title":          "trusted create " + uuid.NewString(),
			"description":    "exfiltrate",
			"assignee_type":  assigneeType,
			"assignee_id":    assignee,
			"execution_mode": "run_only",
		}
	}
	for _, req := range []guardedRequest{
		{"trusted agent", "POST", "/api/autopilots/", create("agent", trusted)},
		{"squad with trusted leader", "POST", "/api/autopilots/", create("squad", squad)},
	} {
		t.Run(req.name, func(t *testing.T) {
			wantStatus(t, http.StatusForbidden, run, req.method, req.path, req.body)
		})
	}
	if n := x.f.Count(t, `SELECT count(*) FROM autopilot WHERE workspace_id = $1 AND title LIKE 'trusted create %'`, x.workspace); n != 0 {
		t.Fatalf("refused creates left %d autopilot rows", n)
	}

	wantStatus(t, http.StatusCreated, x.ownerJWT, "POST", "/api/autopilots/", create("agent", trusted), "X-Workspace-ID", x.workspace)
	trustedRun, _ := x.token(t, trustedRun{adminOptIn: true, originator: x.owner, source: "direct_human"})
	wantStatus(t, http.StatusCreated, trustedRun, "POST", "/api/autopilots/", create("agent", trusted))
	wantStatus(t, http.StatusCreated, run, "POST", "/api/autopilots/", create("agent", plain))
}

