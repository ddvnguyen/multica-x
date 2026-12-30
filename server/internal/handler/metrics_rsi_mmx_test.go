package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// createIssueForMmxIntake creates an issue in the test workspace and registers
// cleanup for its intake and run-score rows.
func createIssueForMmxIntake(t *testing.T, title string) string {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("POST", "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
		"title":  title,
		"status": "todo",
	})
	testHandler.CreateIssue(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateIssue: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var issue IssueResponse
	json.NewDecoder(w.Body).Decode(&issue)
	t.Cleanup(func() {
		ctx := context.Background()
		testPool.Exec(ctx, `DELETE FROM mmx_task_intake WHERE issue_id = $1`, issue.ID)
		testPool.Exec(ctx, `DELETE FROM mmx_run_score WHERE issue_id = $1`, issue.ID)
		testPool.Exec(ctx, testutil.DeleteIssueByID, issue.ID)
	})
	return issue.ID
}

// putMmxIntake calls the intake PUT handler directly for the given issue.
func putMmxIntake(t *testing.T, issueID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("PUT", "/api/issues/"+issueID+"/intake?workspace_id="+testWorkspaceID, body)
	req = withURLParam(req, "issueId", issueID)
	testHandler.putMmxTaskIntake(w, req)
	return w
}

func TestPutMmxTaskIntake_RejectsUnknownTier(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake unknown tier")
	w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C9"})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for complexity_tier C9, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPutMmxTaskIntake_RejectsOutOfRangeComplexity(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake out of range complexity")
	w := putMmxIntake(t, issueID, map[string]any{"complexity": 7})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for complexity 7, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPutMmxTaskIntake_LockedIntakeReturns409(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake locked conflict")
	// The first write locks the intake (locked_at is set on manual PUT).
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("first PUT: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	// A second write must not overwrite a locked row.
	w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C4"})
	if w.Code != http.StatusConflict {
		t.Fatalf("second PUT on locked intake: expected 409, got %d: %s", w.Code, w.Body.String())
	}
}

func TestListMmxRunScores_NonUUIDIssueIDDoesNotPanic(t *testing.T) {
	w := httptest.NewRecorder()
	req := newRequest("GET", "/api/workspaces/"+testWorkspaceID+"/metrics/run-scores?issue_id=NO-SUCH-1", nil)
	req = withURLParam(req, "id", testWorkspaceID)
	testHandler.listMmxRunScores(w, req)
	if w.Code == http.StatusInternalServerError {
		t.Fatalf("non-UUID issue_id must not 500, got %d: %s", w.Code, w.Body.String())
	}
}
