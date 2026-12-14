package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-850/M-852 server half: the full create-issue dialog may pin a Role tier at
// create time. The created issue's first run must carry that tier (explicit),
// an empty pick must fall through to the auto resolver, and a plain Agent must
// not be allowed to pin a tier.

func deleteTasksForIssue(t *testing.T, issueID string) {
	t.Helper()
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE issue_id = $1`, issueID)
	})
}

// A Role plus an explicit tier_id queues the first run on that tier, explicit.
func TestCreateIssueTierPickQueuesPinnedTier(t *testing.T) {
	fix := setupRoleRun(t, 99, false)

	var created IssueResponse
	testutil.Call(t, testHandler.CreateIssue,
		newRequest(http.MethodPost, "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
			"title":         "M-850 create tier pick",
			"status":        "todo",
			"assignee_type": "agent",
			"assignee_id":   fix.roleID,
			"tier_id":       fix.tierB,
		})).Want(http.StatusCreated).JSON(&created)
	deleteTasksForIssue(t, created.ID)

	var gotTier, gotExplicit string
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text, tier_explicit::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		created.ID, fix.roleID).Scan(&gotTier, &gotExplicit); err != nil {
		t.Fatalf("read queued task: %v", err)
	}
	if gotTier != fix.tierB {
		t.Errorf("task tier = %s, want pinned %s", gotTier, fix.tierB)
	}
	if gotExplicit != "true" {
		t.Errorf("task tier_explicit = %s, want true", gotExplicit)
	}
}

// No tier_id leaves the pick to the auto resolver (tier A, the first enabled
// tier of the Role's list), and the task is not marked explicit.
func TestCreateIssueTierPickAutoUsesResolver(t *testing.T) {
	fix := setupRoleRun(t, 99, false)

	var created IssueResponse
	testutil.Call(t, testHandler.CreateIssue,
		newRequest(http.MethodPost, "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
			"title":         "M-850 create auto tier",
			"status":        "todo",
			"assignee_type": "agent",
			"assignee_id":   fix.roleID,
		})).Want(http.StatusCreated).JSON(&created)
	deleteTasksForIssue(t, created.ID)

	var gotTier, gotExplicit string
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text, tier_explicit::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		created.ID, fix.roleID).Scan(&gotTier, &gotExplicit); err != nil {
		t.Fatalf("read queued task: %v", err)
	}
	if gotTier != fix.tierA {
		t.Errorf("task tier = %s, want auto %s", gotTier, fix.tierA)
	}
	if gotExplicit != "false" {
		t.Errorf("task tier_explicit = %s, want false for an auto pick", gotExplicit)
	}
}

// A plain Agent cannot pin a tier: the create write is refused and no run is
// queued (the tier picker is a Role-only affordance).
func TestCreateIssueTierPickPlainAgentRejected(t *testing.T) {
	agentID, _, _, tierFast, _ := tierAgentFixture(t)

	rec := testutil.Call(t, testHandler.CreateIssue,
		newRequest(http.MethodPost, "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
			"title":         "M-850 create plain agent pick",
			"status":        "todo",
			"assignee_type": "agent",
			"assignee_id":   agentID,
			"tier_id":       tierFast,
		})).ResponseRecorder
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
}
