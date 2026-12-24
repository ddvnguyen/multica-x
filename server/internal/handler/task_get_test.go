package handler

import (
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestGetTaskByUserReturnsRunAndEnforcesVisibility pins the M-1145 single-run
// GET: a readable run comes back in the AgentTaskResponse shape (status, error,
// issue linkage, result), while a run the caller cannot see stays a 404 — the
// same privacy gates ListTaskMessagesByUser applies (chat transcripts belong to
// the member who opened the chat).
func TestGetTaskByUserReturnsRunAndEnforcesVisibility(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := seedChatTaskPrivacy(t)
	get := func(userID, taskID string) *testutil.Response {
		req := withURLParam(newRequestAs(userID, http.MethodGet, "/api/tasks/"+taskID, nil), "taskId", taskID)
		req = req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, db.Member{}))
		return testutil.Call(t, testHandler.GetTaskByUser, req)
	}

	var run AgentTaskResponse
	get(f.ownerID, f.issueTaskID).Want(http.StatusOK).JSON(&run)
	if run.ID != f.issueTaskID || run.Status != "running" || run.IssueID == "" {
		t.Fatalf("run = %+v, want the seeded issue task with its issue link", run)
	}
	if run.Error == nil || *run.Error != "issue error" {
		t.Fatalf("run.Error = %v, want the stored error", run.Error)
	}
	if run.Result == nil {
		t.Fatal("run.Result missing; get_run must be able to inspect a result")
	}

	get(testUserID, f.issueTaskID).Want(http.StatusOK)
	get(testUserID, f.chatTaskID).Want(http.StatusNotFound)
	get(testUserID, "99999999-9999-9999-9999-999999999999").Want(http.StatusNotFound)
	get(testUserID, "not-a-uuid").Want(http.StatusBadRequest)
}
