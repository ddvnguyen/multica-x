package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestListTasksByIssueSurfacesClaimFence is the M-769 regression guard for the
// visibility half of the card: a queued run waiting behind an active run of the
// same agent on the same issue must say so, on the same execution-log read an
// operator already uses (`multica issue runs`). Without the fence the row is
// indistinguishable from a scheduler miss, which is how M-767 cost ten minutes
// of manual archaeology.
func TestListTasksByIssueSurfacesClaimFence(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	agentID := createHandlerTestAgent(t, "ClaimFenceAgent", []byte("[]"))
	// A second agent working on the same issue must NOT fence this agent's
	// queue: the serialization scope is per (issue, agent), not per issue.
	otherAgentID := createHandlerTestAgent(t, "ClaimFenceOtherAgent", []byte("[]"))

	var issueID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO issue (workspace_id, title, status, priority, creator_id, creator_type, number, position)
		VALUES ($1, 'claim-fence-issue', 'todo', 'medium', $2, 'member', 92778, 0)
		RETURNING id
	`, testWorkspaceID, testUserID).Scan(&issueID); err != nil {
		t.Fatalf("create issue: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(context.Background(), `DELETE FROM issue WHERE id = $1`, issueID) })
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE issue_id = $1`, issueID)
	})

	enqueue := func(agent string, status string, started bool) string {
		t.Helper()
		var taskID string
		if err := testPool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, issue_id, started_at)
			VALUES ($1, (SELECT runtime_id FROM agent WHERE id = $1), $2, 0, $3, CASE WHEN $4 THEN now() ELSE NULL END)
			RETURNING id
		`, agent, status, issueID, started).Scan(&taskID); err != nil {
			t.Fatalf("create %s task: %v", status, err)
		}
		return taskID
	}

	blockerID := enqueue(agentID, "running", true)
	queuedID := enqueue(agentID, "queued", false)
	enqueue(otherAgentID, "running", true)

	list := func() map[string]AgentTaskResponse {
		t.Helper()
		req := withURLParam(newRequest("GET", "/api/issues/"+issueID+"/tasks", nil), "id", issueID)
		w := httptest.NewRecorder()
		testHandler.ListTasksByIssue(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("list tasks = %d: %s", w.Code, w.Body.String())
		}
		var resp []AgentTaskResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode task list: %v", err)
		}
		byID := make(map[string]AgentTaskResponse, len(resp))
		for _, r := range resp {
			byID[r.ID] = r
		}
		return byID
	}

	rows := list()
	queued, ok := rows[queuedID]
	if !ok {
		t.Fatalf("queued run missing from the list: %+v", rows)
	}
	if queued.ClaimFence == nil {
		t.Fatalf("queued run carries no claim_fence, want it to name %s", blockerID)
	}
	if queued.ClaimFence.BlockedByRunID != blockerID || queued.ClaimFence.BlockedByStatus != "running" {
		t.Fatalf("claim_fence = %+v, want blocked_by_run_id=%s status=running", queued.ClaimFence, blockerID)
	}
	if queued.ClaimFence.QueuedForSeconds < 0 {
		t.Fatalf("queued_for_seconds = %d, want >= 0", queued.ClaimFence.QueuedForSeconds)
	}
	if blocker, ok := rows[blockerID]; !ok || blocker.ClaimFence != nil {
		t.Fatalf("the blocking run must not itself carry a fence: %+v", blocker.ClaimFence)
	}

	// The claim-path lookup (what the daemon logs) must agree with the API
	// view, and must not be fooled by another agent's active run on the issue.
	fence, err := testHandler.Queries.GetClaimFenceBlocker(ctx, parseUUID(agentID))
	if err != nil {
		t.Fatalf("GetClaimFenceBlocker: %v", err)
	}
	if uuidToString(fence.QueuedTaskID) != queuedID || uuidToString(fence.ActiveTaskID) != blockerID {
		t.Fatalf("fence = queued %s blocked by %s, want queued %s blocked by %s",
			uuidToString(fence.QueuedTaskID), uuidToString(fence.ActiveTaskID), queuedID, blockerID)
	}

	// Clearing the blocker must clear the label: the field reports the live
	// fence, not "this row is queued".
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, blockerID); err != nil {
		t.Fatalf("complete blocker: %v", err)
	}
	if got := list()[queuedID]; got.ClaimFence != nil {
		t.Fatalf("claim_fence survived the blocker: %+v", got.ClaimFence)
	}
}
