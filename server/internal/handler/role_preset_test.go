package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// M-648: a preset bound to a Role is an explicit pick of its tier under the
// Role rules — role-keyed list, enabled, manual-only owner gate, Role access
// — with no fallback to another tier. Before the fix, every such preset
// failed at enqueue: applyRoleTierResolution returned errUnknownTier for any
// override carrying a PresetID.

func rolePresetForTest(t *testing.T, roleID, tierID string) string {
	t.Helper()
	enableAgentPresetsForTest(t)
	return dbfx.Insert(t, "agent_preset", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "M-648 role preset " + fmt.Sprint(time.Now().UnixNano()),
		"agent_id":     roleID,
		"tier_id":      tierID,
	})
}

// A Role preset for a tier in the Role's list starts a run on that tier.
func TestRolePresetStartsRunOnItsTier(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	presetID := rolePresetForTest(t, fix.roleID, fix.tierB)
	issue := createIssueForTest(t, map[string]any{"title": "M-648 role preset assign", "status": "todo"})

	var resp IssueResponse
	testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": fix.roleID, "preset_id": presetID,
		}), "id", issue.ID)).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued (preset should stamp tier B)", resp.RunOutcome)
	}
	var gotTier string
	var explicit bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text, tier_explicit FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		issue.ID, fix.roleID).Scan(&gotTier, &explicit); err != nil || gotTier != fix.tierB {
		t.Fatalf("task tier = %q, want %q (err %v)", gotTier, fix.tierB, err)
	}
	if !explicit {
		t.Fatal("task tier_explicit = false, want true for a preset pick")
	}
}

// A Role preset for a tier outside the Role's list is refused, with no run.
func TestRolePresetOutsideRoleRefused(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	suffix := fmt.Sprint(time.Now().UnixNano())
	foreign := insertReturning(t, fmt.Sprintf(`
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, roles)
		VALUES ($1, 'm648-foreign-%s', 5, $2, 'codebuddy', 'm648-model-foreign', 99, true, ARRAY['management']::text[])
		RETURNING id`, suffix), testWorkspaceID, fix.rtB)
	presetID := rolePresetForTest(t, fix.roleID, foreign)
	issue := createIssueForTest(t, map[string]any{"title": "M-648 foreign preset assign", "status": "todo"})

	rec := testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": fix.roleID, "preset_id": presetID,
		}), "id", issue.ID)).ResponseRecorder
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	if got := taskCountFor(t, issue.ID, fix.roleID); got != 0 {
		t.Fatalf("queued tasks = %d, want 0 (a refused preset must not start a run)", got)
	}
}

// A manual-only tier preset needs a workspace owner: a member pick is
// refused, an owner pick stamps the tier.
func TestRolePresetManualOnlyOwnerGate(t *testing.T) {
	// A public_to Role with a workspace target: any member may pick it, but
	// the manual-only tier inside still needs a workspace owner.
	fix := setupRoleRun(t, 99, false)
	dbfx.Exec(t, `UPDATE agent SET permission_mode = 'public_to' WHERE id = $1`, fix.roleID)
	dbfx.Exec(t, `INSERT INTO agent_invocation_target (agent_id, target_type, target_id) VALUES ($1, 'workspace', $1)`, fix.roleID)
	dbfx.Exec(t, `UPDATE model_tier SET manual_only = true, auto_pick = false WHERE id = $1`, fix.tierB)
	presetID := rolePresetForTest(t, fix.roleID, fix.tierB)
	memberUser := dbfx.User(t, "m648 member", fmt.Sprintf("m648-member-%d@multica.test", time.Now().UnixNano()))
	dbfx.Member(t, testWorkspaceID, memberUser, "member")
	memberIssue := createIssueForTest(t, map[string]any{"title": "M-648 member preset assign", "status": "todo"})
	memberRec := testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequestAs(memberUser, http.MethodPut, "/api/issues/"+memberIssue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": fix.roleID, "preset_id": presetID,
		}), "id", memberIssue.ID)).ResponseRecorder
	if memberRec.Code != http.StatusConflict {
		t.Fatalf("member status = %d, want 409; body = %s", memberRec.Code, memberRec.Body.String())
	}
	ownerIssue := createIssueForTest(t, map[string]any{"title": "M-648 owner preset assign", "status": "todo"})
	var resp IssueResponse
	testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+ownerIssue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": fix.roleID, "preset_id": presetID,
		}), "id", ownerIssue.ID)).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.Status != DispatchQueued {
		t.Fatalf("owner run_outcome = %+v, want queued", resp.RunOutcome)
	}
}

// A `preset` mention on a Role queues on the preset's tier. The comment path
// resolves a preset to a tier name and passes only the TierID on, so it never
// hit the PresetID refusal — it rides the same Role-rules check the assign
// path enforces at the write boundary.
func TestRolePresetMentionQueuesOnPresetTier(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	presetID := rolePresetForTest(t, fix.roleID, fix.tierB)
	issueID := dbfx.Issue(t, "M-648 preset mention queues", testutil.Cols{})
	content := fmt.Sprintf("[@Preset](mention://preset/%s) please take a look", presetID)
	postCommentForTriggerPreviewTest(t, issueID, map[string]any{"content": content})
	if got := taskCountFor(t, issueID, fix.roleID); got != 1 {
		t.Fatalf("queued tasks = %d, want 1 (preset mention should start a run)", got)
	}
	var gotTier string
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		issueID, fix.roleID).Scan(&gotTier); err != nil || gotTier != fix.tierB {
		t.Fatalf("mention task tier = %q, want %q (err %v)", gotTier, fix.tierB, err)
	}
}

// A `preset` mention naming a tier outside the Role's list is blocked as
// tier_unavailable and starts no run.
func TestRolePresetMentionOutsideRoleBlocked(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	suffix := fmt.Sprint(time.Now().UnixNano())
	foreign := insertReturning(t, fmt.Sprintf(`
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, roles)
		VALUES ($1, 'm648-mention-foreign-%s', 5, $2, 'codebuddy', 'm648-model-foreign', 99, true, ARRAY['management']::text[])
		RETURNING id`, suffix), testWorkspaceID, fix.rtB)
	presetID := rolePresetForTest(t, fix.roleID, foreign)
	issueID := dbfx.Issue(t, "M-648 preset mention blocked", testutil.Cols{})
	content := fmt.Sprintf("[@Preset](mention://preset/%s) please take a look", presetID)
	w := httptest.NewRecorder()
	r := newRequest(http.MethodPost, "/api/issues/"+issueID+"/comments", map[string]any{"content": content})
	r = withURLParam(r, "id", issueID)
	testHandler.CreateComment(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateComment: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var resp CommentResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode created comment: %v", err)
	}
	blocked := false
	for _, o := range resp.TriggerOutcomes {
		if o.TargetID == presetID && o.Status == DispatchBlocked && o.ReasonCode == ReasonTierUnavailable {
			blocked = true
		}
	}
	if !blocked {
		t.Fatalf("comment trigger_outcomes = %+v, want tier_unavailable block for %s", resp.TriggerOutcomes, presetID)
	}
	if got := taskCountFor(t, issueID, fix.roleID); got != 0 {
		t.Fatalf("queued tasks = %d, want 0 (a refused preset mention must not start a run)", got)
	}
}

// A queued retry of the preset task re-authorizes the same explicit pick:
// revoking the member's path to the tier keeps the row parked instead of
// falling back or stamping another tier.
func TestRolePresetRetryRevalidates(t *testing.T) {
	fix := setupRoleRun(t, 1, true)
	dbfx.Task(t, fix.roleID, testutil.Cols{
		"runtime_id": fix.rtA, "tier_id": fix.tierA, "status": "running",
	})
	ctx := context.Background()
	presetID := rolePresetForTest(t, fix.roleID, fix.tierA)
	task, err := testHandler.TaskService.EnqueueTaskForIssueWithTierHandoff(ctx, fix.issue(t), "", parseUUID(testUserID), false,
		service.TierTriggerOverride{TierID: parseUUID(fix.tierA), PresetID: parseUUID(presetID), PresetAgentID: parseUUID(fix.roleID), Requester: parseUUID(testUserID)})
	if err != nil {
		t.Fatalf("enqueue parked preset: %v", err)
	}
	if task.RuntimeID.Valid || !task.TierParked {
		t.Fatalf("task runtime=%v parked=%v, want runtime-less parked row", task.RuntimeID, task.TierParked)
	}
	// The tier leaves the Role's list AND a slot frees: without revalidation
	// the sweep would stamp the row. It must stay parked instead.
	dbfx.Exec(t, `DELETE FROM model_tier_role WHERE tier_id = $1 AND role = 'engineer'`, fix.tierA)
	dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE runtime_id = $1 AND status = 'running' AND tier_id = $2`, fix.rtA, fix.tierA)
	for _, row := range testHandler.TaskService.RestampRuntimelessTierTasks(ctx) {
		if uuidToString(row.ID) == uuidToString(task.ID) {
			t.Fatal("preset pick was restamped after its tier left the Role list")
		}
	}
	var parked bool
	if err := testPool.QueryRow(ctx, `SELECT tier_parked FROM agent_task_queue WHERE id = $1`, uuidToString(task.ID)).Scan(&parked); err != nil || !parked {
		t.Fatalf("parked=%v (err %v), want the row still parked", parked, err)
	}
}

// the row parks on its own tier and restamps when a slot frees.
func TestRolePresetFullTierParksAndRestamps(t *testing.T) {
	fix := setupRoleRun(t, 1, true)
	dbfx.Task(t, fix.roleID, testutil.Cols{
		"runtime_id": fix.rtA, "tier_id": fix.tierA, "status": "running",
	})
	presetID := rolePresetForTest(t, fix.roleID, fix.tierA)
	issue := createIssueForTest(t, map[string]any{"title": "M-648 parked preset assign", "status": "todo"})

	var resp IssueResponse
	testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": fix.roleID, "preset_id": presetID,
		}), "id", issue.ID)).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued (parked on the full tier)", resp.RunOutcome)
	}
	var runtimeNull bool
	var parked bool
	var tierID string
	var contextJSON []byte
	if err := testPool.QueryRow(context.Background(),
		`SELECT runtime_id IS NULL, tier_parked, tier_id::text, context FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		issue.ID, fix.roleID).Scan(&runtimeNull, &parked, &tierID, &contextJSON); err != nil {
		t.Fatalf("read parked preset task: %v", err)
	}
	if !runtimeNull || !parked || tierID != fix.tierA {
		t.Fatalf("parked task runtime_null=%v parked=%v tier=%s, want true/true/%s", runtimeNull, parked, tierID, fix.tierA)
	}
	var metadata map[string]any
	if err := json.Unmarshal(contextJSON, &metadata); err != nil {
		t.Fatalf("decode task context: %v", err)
	}
	if metadata["requested_preset_id"] != presetID || metadata["requested_tier_id"] != fix.tierA {
		t.Fatalf("requested metadata = %#v, want preset %s and tier %s", metadata, presetID, fix.tierA)
	}

	// Free the slot, then the capacity-change sweep must stamp this exact row.
	// (Delete the blocker: dispatched rows still occupy their slot.)
	dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE runtime_id = $1 AND status = 'running' AND tier_id = $2`, fix.rtA, fix.tierA)
	stamped := testHandler.TaskService.RestampRuntimelessTierTasks(context.Background())
	found := false
	for _, row := range stamped {
		if uuidToString(row.ID) != "" && uuidToString(row.IssueID) == issue.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("sweep did not restamp the parked preset row")
	}
	var gotTier, gotRuntime string
	var stillParked bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text, runtime_id::text, tier_parked FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		issue.ID, fix.roleID).Scan(&gotTier, &gotRuntime, &stillParked); err != nil {
		t.Fatalf("read restamped task: %v", err)
	}
	if gotTier != fix.tierA || gotRuntime != fix.rtA || stillParked {
		t.Fatalf("restamped tier/runtime/parked = %s/%s/%v, want %s/%s/false", gotTier, gotRuntime, stillParked, fix.tierA, fix.rtA)
	}
}

// A preset naming another agent's id stays refused on a Role: the
// PresetAgentID guard is identity, not just any valid preset.
func TestRolePresetForAnotherAgentRefused(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	otherRole := setupRoleRun(t, 99, false)
	presetID := rolePresetForTest(t, otherRole.roleID, otherRole.tierA)
	ctx := context.Background()
	_, err := testHandler.TaskService.EnqueueTaskForIssueWithTierHandoff(ctx, fix.issue(t), "", parseUUID(testUserID), false,
		service.TierTriggerOverride{TierID: parseUUID(otherRole.tierA), PresetID: parseUUID(presetID), PresetAgentID: parseUUID(otherRole.roleID), Requester: parseUUID(testUserID)})
	if err == nil {
		t.Fatal("preset bound to another agent was accepted on this Role")
	}
}

// A runtime/model override on a Role stays refused — untouched by the preset fix.
func TestRoleRuntimeOverrideStillRefused(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	_, err := testHandler.TaskService.EnqueueTaskForIssueWithTierHandoff(ctx, fix.issue(t), "", parseUUID(testUserID), false,
		service.TierTriggerOverride{RuntimeID: parseUUID(fix.rtA), Model: "m648-model", Requester: parseUUID(testUserID)})
	if err == nil {
		t.Fatal("runtime/model override on a Role was accepted")
	}
}
