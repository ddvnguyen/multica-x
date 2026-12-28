package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-597 G2. An agent actor's assign carries no member id — memberActorUserID is
// deliberately invalid for actor_type=agent so an agent id can never become an
// accountable human — so the Role pick reached authorizeRoleForRun with no
// requester and the enqueue died with "role is not accessible to this member".
// The write boundary had already authorised the very same assignment against the
// resolved human originator (issue.go validateAssigneePair → canInvokeAgent with
// invokeOriginatorFromRequest), so the API reported a run that could never be
// created.
//
// These tests drive the real UpdateIssue handler as a task-token agent actor, so
// they cover the wiring (resolveActor → dispatchIssueRun → enqueue), not only
// the service helper.

// m597AgentRun seeds an agent actor plus one running task of its own. The task's
// originator is the human the agent acts for; "" leaves the run unattributed —
// the schedule/webhook shape that only a public_to workspace Role admits.
func m597AgentRun(t *testing.T, name, originator string) (agentID, taskID string) {
	t.Helper()
	agentID = createHandlerTestAgent(t, name, nil)
	own := dbfx.Issue(t, name+" issue", testutil.Cols{})
	cols := testutil.Cols{
		"issue_id":   own,
		"runtime_id": handlerTestRuntimeID(t),
		"status":     "running",
	}
	if originator != "" {
		cols["originator_user_id"] = originator
		cols["accountable_user_id"] = originator
	}
	return agentID, dbfx.Task(t, agentID, cols)
}

// m597RoleAssignTarget is an unassigned issue to hand to the Role.
func m597RoleAssignTarget(t *testing.T, title string) string {
	t.Helper()
	return dbfx.Issue(t, title, testutil.Cols{"status": "todo"})
}

func m597AssignAsAgent(t *testing.T, issueID, roleID, agentID, taskID string) *testutil.Response {
	t.Helper()
	req := agentRequest(http.MethodPut, "/api/issues/"+issueID, map[string]any{
		"assignee_type": "agent",
		"assignee_id":   roleID,
	}, agentID, taskID)
	return testutil.Call(t, testHandler.UpdateIssue, withURLParam(req, "id", issueID))
}

// An agent actor delegating to a Role on behalf of the owner must resolve the
// Role's tier and enqueue the run, exactly as the member path does.
func TestAgentActorAssignToRoleQueuesRun(t *testing.T) {
	fix := setupRoleRun(t, 1, true)
	coordinator, sourceTask := m597AgentRun(t, roleTestName("M-597 assign coordinator"), testUserID)
	target := m597RoleAssignTarget(t, "M-597 role assign target "+roleTestName(""))

	var resp IssueResponse
	m597AssignAsAgent(t, target, fix.roleID, coordinator, sourceTask).Want(http.StatusOK).JSON(&resp)
	wantRunOutcome(t, resp.RunOutcome, "agent", fix.roleID, DispatchQueued, ReasonQueued)

	if got := taskCountFor(t, target, fix.roleID); got != 1 {
		t.Fatalf("tasks = %d, want the assign to enqueue one Role run", got)
	}
	var tierID, runtimeID string
	dbfx.QueryRow(t, `SELECT COALESCE(tier_id::text, ''), COALESCE(runtime_id::text, '')
		FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`, target, fix.roleID).Scan(&tierID, &runtimeID)
	if tierID != fix.tierA || runtimeID != fix.rtA {
		t.Fatalf("queued run tier=%q runtime=%q, want the Role's first tier %q/%q", tierID, runtimeID, fix.tierA, fix.rtA)
	}
}

// The same delegation from an unattributed run stays denied for a private Role:
// with no human at the top of the chain there is nobody to authorise, so the
// write is refused and nothing is queued or reassigned.
func TestAgentActorAssignToRoleWithoutOriginatorIsDenied(t *testing.T) {
	fix := setupRoleRun(t, 1, true)
	coordinator, sourceTask := m597AgentRun(t, roleTestName("M-597 unattributed coordinator"), "")
	target := m597RoleAssignTarget(t, "M-597 unattributed assign target "+roleTestName(""))

	m597AssignAsAgent(t, target, fix.roleID, coordinator, sourceTask).Want(http.StatusForbidden)

	if got := taskCountFor(t, target, fix.roleID); got != 0 {
		t.Fatalf("tasks = %d, want an unattributed agent assign to queue nothing", got)
	}
	var assigneeID string
	dbfx.QueryRow(t, `SELECT COALESCE(assignee_id::text, '') FROM issue WHERE id = $1`, target).Scan(&assigneeID)
	if assigneeID == fix.roleID {
		t.Fatal("a refused Role assignment must not be written to the issue")
	}
}

// m1247ShareRole opens the fixture's private Role to the whole workspace or to
// one member.
func m1247ShareRole(t *testing.T, roleID, targetType, targetID string) {
	t.Helper()
	dbfx.Exec(t, `UPDATE agent SET permission_mode='public_to' WHERE id=$1`, roleID)
	dbfx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, $2, $3)`, roleID, targetType, targetID)
}

// M-1247: an unattributed agent can hand work to a public_to workspace Role, by
// assignment and by @mention, just as it can to a regular Agent. The run keeps
// no originator. A member-scoped Role stays closed to it.
func TestUnattributedAgentRoleAccess(t *testing.T) {
	for _, tc := range []struct {
		name, targetType, targetID string
		allowed                    bool
	}{
		{name: "workspace Role", targetType: "workspace", targetID: testWorkspaceID, allowed: true},
		{name: "member-scoped Role", targetType: "member", targetID: testUserID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := setupRoleRun(t, 99, true)
			m1247ShareRole(t, fix.roleID, tc.targetType, tc.targetID)
			coordinator, sourceTask := m597AgentRun(t, roleTestName("M-1247 coordinator"), "")
			want := 0
			if tc.allowed {
				want = 1
			}

			// Agent-created issues carry no human anywhere in their provenance.
			agentIssue := func(title string) string {
				return dbfx.Issue(t, title+roleTestName(""), testutil.Cols{
					"status": "todo", "creator_type": "agent", "creator_id": coordinator,
				})
			}

			assigned := agentIssue("M-1247 assign ")
			status := http.StatusForbidden
			if tc.allowed {
				status = http.StatusOK
			}
			m597AssignAsAgent(t, assigned, fix.roleID, coordinator, sourceTask).Want(status)

			mentioned := agentIssue("M-1247 mention ")
			req := agentRequest(http.MethodPost, "/api/issues/"+mentioned+"/comments", map[string]any{
				"content": "[@Role](mention://agent/" + fix.roleID + ") please take this",
			}, coordinator, sourceTask)
			testutil.Call(t, testHandler.CreateComment, withURLParam(req, "id", mentioned)).Want(http.StatusCreated)

			for way, issueID := range map[string]string{"assign": assigned, "mention": mentioned} {
				if got := taskCountFor(t, issueID, fix.roleID); got != want {
					t.Errorf("%s: tasks = %d, want %d", way, got, want)
				}
				var attributed int
				dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND originator_user_id IS NOT NULL`, issueID).Scan(&attributed)
				if attributed != 0 {
					t.Errorf("%s: an unattributed hand-off must not gain an originator", way)
				}
			}
		})
	}
}
