package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// restoreWorkspaceSettings snapshots and restores a workspace's settings row
// so tests that toggle workspace behavior cannot leak into their neighbors.
func restoreWorkspaceSettings(t *testing.T, wsID string) {
	t.Helper()
	var snapshot []byte
	dbfx.QueryRow(t, `SELECT settings FROM workspace WHERE id=$1`, wsID).Scan(&snapshot)
	t.Cleanup(func() {
		if len(snapshot) == 0 {
			dbfx.Exec(t, `UPDATE workspace SET settings='{}'::jsonb WHERE id=$1`, wsID)
			return
		}
		dbfx.Exec(t, `UPDATE workspace SET settings=$2::jsonb WHERE id=$1`, wsID, string(snapshot))
	})
}

func setBarrierClosingStatuses(t *testing.T, wsID string, keys []string) {
	t.Helper()
	body := map[string]any{"settings": map[string]any{issuestatus.BarrierClosingStatusesKey: keys}}
	req := withURLParam(newRequest("PATCH", "/api/workspaces/"+wsID, body), "id", wsID)
	testutil.Call(t, testHandler.UpdateWorkspace, req).Want(http.StatusOK)
}

// TestBarrierClosingStatusPredicateSQLMatchesGoMirror runs the SQL predicate
// and the Go mirror over the same status matrix (built-in, custom, archived
// excluded, both vias, several settings shapes) so the application cannot
// drift from issue_status_closes_barrier (M-1007 review condition).
func TestBarrierClosingStatusPredicateSQLMatchesGoMirror(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	seedTestCatalog(t)
	createTestCustomStatus(t, "gate_review", "started")
	createTestCustomStatus(t, "gate_ship", "done")
	restoreWorkspaceSettings(t, testWorkspaceID)

	statuses := []string{
		"backlog", "todo", "in_progress", "in_review", "blocked", "done", "cancelled",
		"gate_review", "gate_ship",
	}
	settingsShapes := []string{
		`{}`,
		`{"barrier_closing_statuses":[]}`,
		`{"barrier_closing_statuses":["in_review"]}`,
		`{"barrier_closing_statuses":["in_review","gate_review"]}`,
		`{"barrier_closing_statuses":"in_review"}`,
	}
	vias := []string{"stage", "manual"}
	ctx := context.Background()
	for _, settings := range settingsShapes {
		dbfx.Exec(t, `UPDATE workspace SET settings=$2::jsonb WHERE id=$1`, testWorkspaceID, settings)
		for _, status := range statuses {
			category, err := issuestatus.CategoryWithError(ctx, testHandler.Queries, parseUUID(testWorkspaceID), status)
			if err != nil {
				t.Fatalf("resolve category for %q: %v", status, err)
			}
			for _, via := range vias {
				var sqlClosed bool
				if err := testPool.QueryRow(ctx, `SELECT issue_status_closes_barrier($1,$2,$3)`, parseUUID(testWorkspaceID), status, via).Scan(&sqlClosed); err != nil {
					t.Fatalf("SQL predicate (%s, %s, %s): %v", settings, status, via, err)
				}
				goClosed := issuestatus.StatusClosesBarrier([]byte(settings), status, category, via)
				if sqlClosed != goClosed {
					t.Fatalf("parity mismatch settings=%s status=%s category=%s via=%s: SQL=%v Go=%v", settings, status, category, via, sqlClosed, goClosed)
				}
			}
		}
	}
}

// Default workspaces keep the old rule: a staged sub-issue sitting in in_review
// still blocks later stages.
func TestBarrierClosingStatusesDefaultUnchanged(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	seedTestCatalog(t)
	restoreWorkspaceSettings(t, testWorkspaceID)
	dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'barrier_closing_statuses' WHERE id=$1`, testWorkspaceID)

	parent := blockerTestIssue(t, map[string]any{"status": "todo"})
	earlier := blockerTestIssue(t, map[string]any{"status": "todo", "parent_issue_id": parent.ID, "stage": 1})
	later := blockerTestIssue(t, map[string]any{"status": "todo", "parent_issue_id": parent.ID, "stage": 2})
	updateIssueForTest(t, earlier.ID, map[string]any{"status": "in_review"}).Want(200)

	var detail IssueResponse
	req := withURLParam(newRequest("GET", "/api/issues/"+later.ID, nil), "id", later.ID)
	testutil.Call(t, testHandler.GetIssue, req).Want(200).JSON(&detail)
	if detail.BlockedCount != 1 || len(detail.BlockedBy) != 1 || detail.BlockedBy[0].Closed {
		t.Fatalf("default workspace: in_review earlier stage should still block, got %+v", detail.BlockedBy)
	}
}

// Setting barrier_closing_statuses=["in_review"] releases a later stage when
// the earlier stage reaches in_review, but a manual blocked_by edge on the
// same status stays open until done/cancelled. Reopening re-blocks.
func TestBarrierClosingStatusesStageOnlyAndReopens(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	seedTestCatalog(t)
	restoreWorkspaceSettings(t, testWorkspaceID)
	dbfx.Exec(t, `UPDATE workspace SET settings = settings - 'barrier_closing_statuses' WHERE id=$1`, testWorkspaceID)

	agent := handlerTestAgentID(t)
	parent := blockerTestIssue(t, map[string]any{"status": "todo"})
	earlier := blockerTestIssue(t, map[string]any{"status": "todo", "parent_issue_id": parent.ID, "stage": 1})
	later := blockerTestIssue(t, map[string]any{"status": "todo", "parent_issue_id": parent.ID, "stage": 2, "assignee_type": "agent", "assignee_id": agent})
	manualBlocker := blockerTestIssue(t, map[string]any{"status": "todo"})
	manualDependent := blockerTestIssue(t, map[string]any{"status": "todo", "blocked_by": []string{manualBlocker.ID}})
	updateIssueForTest(t, earlier.ID, map[string]any{"status": "in_review"}).Want(200)
	updateIssueForTest(t, manualBlocker.ID, map[string]any{"status": "in_review"}).Want(200)

	setBarrierClosingStatuses(t, testWorkspaceID, []string{"in_review"})

	detailOf := func(id string) IssueResponse {
		t.Helper()
		var issue IssueResponse
		req := withURLParam(newRequest("GET", "/api/issues/"+id, nil), "id", id)
		testutil.Call(t, testHandler.GetIssue, req).Want(200).JSON(&issue)
		return issue
	}
	laterDetail := detailOf(later.ID)
	if laterDetail.BlockedCount != 0 || len(laterDetail.BlockedBy) != 1 || !laterDetail.BlockedBy[0].Closed {
		t.Fatalf("stage barrier should close on in_review: %+v", laterDetail.BlockedBy)
	}
	manualDetail := detailOf(manualDependent.ID)
	if manualDetail.BlockedCount != 1 || len(manualDetail.BlockedBy) != 1 || manualDetail.BlockedBy[0].Closed {
		t.Fatalf("manual edge must keep the baseline rule: %+v", manualDetail.BlockedBy)
	}
	// Dependents view keeps its own meaning: the dependent's status under the
	// same predicate. A todo dependent reads open; an in_review one closes.
	earlierDetail := detailOf(earlier.ID)
	if earlierDetail.Blocking == nil || len(*earlierDetail.Blocking) != 1 || (*earlierDetail.Blocking)[0].Via != "stage" || (*earlierDetail.Blocking)[0].Closed {
		t.Fatalf("todo stage dependent should read open: %+v", earlierDetail.Blocking)
	}

	// The armed blockers_done wake for the later stage fires its run.
	svc := service.IssueWakeupService{Tasks: testHandler.TaskService}
	if err := svc.TickWorkspaces(context.Background(), parseUUID(testWorkspaceID)); err != nil {
		t.Fatal(err)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND context->>'wakeup_system'='blockers_done'`, later.ID); n != 1 {
		t.Fatalf("released stage queued %d blockers_done runs, want 1", n)
	}

	// Blocked filter drops the issue whose barrier closed.
	var list struct {
		Issues []IssueResponse `json:"issues"`
	}
	testutil.Call(t, testHandler.ListIssues, newRequest("GET", "/api/issues?workspace_id="+testWorkspaceID+"&blocked=true&limit=100", nil)).Want(200).JSON(&list)
	foundManual := false
	for _, row := range list.Issues {
		if row.ID == later.ID {
			t.Fatal("blocked filter listed an issue whose stage barrier closed on in_review")
		}
		if row.ID == manualDependent.ID {
			foundManual = true
		}
	}
	if !foundManual {
		var open bool
		_ = testPool.QueryRow(context.Background(), `SELECT issue_has_open_blockers($1,$2)`, parseUUID(testWorkspaceID), parseUUID(manualDependent.ID)).Scan(&open)
		var pred bool
		_ = testPool.QueryRow(context.Background(), `SELECT issue_has_open_blockers(i.workspace_id,i.id) AND NOT issue_status_closes_barrier(i.workspace_id,i.status,'stage') FROM issue i WHERE i.id=$1`, parseUUID(manualDependent.ID)).Scan(&pred)
		t.Fatalf("blocked filter dropped a manual-edge dependent: listed=%d open=%v pred=%v manualDependent=%s", len(list.Issues), open, pred, manualDependent.ID)
	}

	updateIssueForTest(t, later.ID, map[string]any{"status": "in_review"}).Want(200)
	if got := detailOf(earlier.ID); got.Blocking == nil || len(*got.Blocking) != 1 || !(*got.Blocking)[0].Closed {
		t.Fatalf("in_review stage dependent should read closed: %+v", got.Blocking)
	}

	// Reopening re-blocks the stage barrier (runs already started are untouched).
	updateIssueForTest(t, earlier.ID, map[string]any{"status": "in_progress"}).Want(200)
	if got := detailOf(later.ID); got.BlockedCount != 1 || got.BlockedBy[0].Closed {
		t.Fatalf("reopening should re-block later stage: %+v", got.BlockedBy)
	}
	// Done still closes the manual edge regardless of the setting.
	updateIssueForTest(t, manualBlocker.ID, map[string]any{"status": "done"}).Want(200)
	if got := detailOf(manualDependent.ID); got.BlockedCount != 0 {
		t.Fatalf("done blocker should close manual edge: %+v", got.BlockedBy)
	}
}

// Settings PATCH merges over stored workspace.settings (M-1007 condition) and
// validates barrier_closing_statuses against the active workspace catalog.
func TestUpdateWorkspaceSettingsMergeAndBarrierValidation(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	wsID := dbfx.Insert(t, "workspace", testutil.Cols{
		"name": "Barrier settings", "slug": "barrier-settings-test", "description": "", "issue_prefix": "BST",
	})
	dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	_, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE slug=$1 AND id<>$2`, "barrier-settings-test", wsID)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id=$1`, wsID)
	})
	if err := issuestatus.Ensure(context.Background(), testHandler.Queries, parseUUID(wsID)); err != nil {
		t.Fatalf("seed catalog: %v", err)
	}

	patch := func(settings map[string]any) (int, map[string]any) {
		t.Helper()
		req := withURLParam(newRequest("PATCH", "/api/workspaces/"+wsID, map[string]any{"settings": settings}), "id", wsID)
		resp := testutil.Call(t, testHandler.UpdateWorkspace, req)
		var body map[string]any
		_ = json.Unmarshal(resp.Body.Bytes(), &body)
		stored, _ := body["settings"].(map[string]any)
		return resp.Code, stored
	}

	code, stored := patch(map[string]any{"co_authored_by_enabled": false, "pr_merge_status": "none"})
	if code != http.StatusOK || stored["co_authored_by_enabled"] != false {
		t.Fatalf("initial settings write: code=%d settings=%v", code, stored)
	}
	code, stored = patch(map[string]any{issuestatus.BarrierClosingStatusesKey: []string{"in_review", "in_review"}})
	if code != http.StatusOK {
		t.Fatalf("barrier setting write: code=%d body=%v", code, stored)
	}
	if stored["co_authored_by_enabled"] != false || stored["pr_merge_status"] != "none" {
		t.Fatalf("settings PATCH clobbered other keys: %v", stored)
	}
	keys, _ := stored[issuestatus.BarrierClosingStatusesKey].([]any)
	if len(keys) != 1 || keys[0] != "in_review" {
		t.Fatalf("barrier setting not normalized/deduplicated: %v", stored[issuestatus.BarrierClosingStatusesKey])
	}

	if code, _ := patch(map[string]any{issuestatus.BarrierClosingStatusesKey: []string{"nope"}}); code != http.StatusBadRequest {
		t.Fatalf("unknown status: code=%d, want 400", code)
	}
	if code, _ := patch(map[string]any{issuestatus.BarrierClosingStatusesKey: "in_review"}); code != http.StatusBadRequest {
		t.Fatalf("non-array status setting: code=%d, want 400", code)
	}
	// Archived statuses cannot be selected.
	custom := createTestCustomStatus(t, "gate_archived", "started")
	if _, err := testPool.Exec(context.Background(), `UPDATE issue_status SET archived_at=now() WHERE id=$1`, custom.ID); err != nil {
		t.Fatal(err)
	}
	if code, _ := patch(map[string]any{issuestatus.BarrierClosingStatusesKey: []string{"gate_archived"}}); code != http.StatusBadRequest {
		t.Fatalf("archived status: code=%d, want 400", code)
	}
	// Failed writes left the stored setting intact.
	ws, err := testHandler.Queries.GetWorkspace(context.Background(), parseUUID(wsID))
	if err != nil {
		t.Fatal(err)
	}
	var storedMap map[string]any
	_ = json.Unmarshal(ws.Settings, &storedMap)
	if got, _ := storedMap[issuestatus.BarrierClosingStatusesKey].([]any); len(got) != 1 || got[0] != "in_review" {
		t.Fatalf("rejected write changed stored setting: %v", storedMap)
	}
	// A JSON null removes the key without touching the rest.
	code, stored = patch(map[string]any{issuestatus.BarrierClosingStatusesKey: nil})
	if code != http.StatusOK {
		t.Fatalf("null removal: code=%d", code)
	}
	if _, exists := stored[issuestatus.BarrierClosingStatusesKey]; exists {
		t.Fatalf("null did not remove setting: %v", stored)
	}
	if stored["co_authored_by_enabled"] != false {
		t.Fatalf("null removal clobbered other keys: %v", stored)
	}
}
