package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// issue_create_form on workspace settings (M-1007 Part B) is validated against
// the active property catalog: ordered {property_id, required} entries, deduped
// ids, no unknown/archived ids, and a JSON null removes the key.
func TestUpdateWorkspaceSettingsCreateFormValidation(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	suffix := uuid.NewString()[:8]
	wsID := dbfx.Workspace(t, "Create form settings "+suffix, "create-form-settings-"+suffix)
	ctx := context.Background()
	if _, err := testPool.Exec(ctx, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID); err != nil {
		t.Fatalf("insert owner member: %v", err)
	}

	propA := dbfx.Insert(t, "issue_property", testutil.Cols{"workspace_id": wsID, "name": "Tier", "type": "text"})
	propB := dbfx.Insert(t, "issue_property", testutil.Cols{"workspace_id": wsID, "name": "Owner team", "type": "text"})
	archived := dbfx.Insert(t, "issue_property", testutil.Cols{
		"workspace_id": wsID, "name": "Old field", "type": "text", "archived_at": testutil.Raw("now()"),
	})

	var lastRaw string
	patch := func(settings map[string]any) (int, map[string]any) {
		t.Helper()
		req := withURLParam(newRequest("PATCH", "/api/workspaces/"+wsID, map[string]any{"settings": settings}), "id", wsID)
		resp := testutil.Call(t, testHandler.UpdateWorkspace, req)
		lastRaw = resp.Body.String()
		var body map[string]any
		_ = json.Unmarshal(resp.Body.Bytes(), &body)
		stored, _ := body["settings"].(map[string]any)
		return resp.Code, stored
	}

	code, stored := patch(map[string]any{"co_authored_by_enabled": false})
	if code != http.StatusOK {
		t.Fatalf("initial settings write: code=%d", code)
	}
	code, stored = patch(map[string]any{
		IssueCreateFormKey: []map[string]any{
			{"property_id": propB, "required": true},
			{"property_id": propA},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("create-form write: code=%d settings=%v body=%s", code, stored, lastRaw)
	}
	if stored["co_authored_by_enabled"] != false {
		t.Fatalf("create-form PATCH clobbered other keys: %v", stored)
	}
	entries, _ := stored[IssueCreateFormKey].([]any)
	if len(entries) != 2 {
		t.Fatalf("entries not normalized to 2: %v", stored[IssueCreateFormKey])
	}
	first, _ := entries[0].(map[string]any)
	if first["property_id"] != propB || first["required"] != true {
		t.Fatalf("order/required not preserved: %v", first)
	}
	second, _ := entries[1].(map[string]any)
	if second["property_id"] != propA || second["required"] != false {
		t.Fatalf("missing required defaults to false: %v", second)
	}

	reject := []map[string]any{
		{IssueCreateFormKey: []any{map[string]any{"property_id": "not-a-uuid"}}},
		{IssueCreateFormKey: []any{map[string]any{"property_id": uuid.NewString()}}},
		{IssueCreateFormKey: []any{map[string]any{"property_id": archived}}},
		{IssueCreateFormKey: []any{map[string]any{"property_id": propA}, map[string]any{"property_id": propA}}},
		{IssueCreateFormKey: []any{map[string]any{"property_id": propA, "required": "yes"}}},
		{IssueCreateFormKey: []any{"not-an-object"}},
		{IssueCreateFormKey: "not-an-array"},
	}
	for _, settings := range reject {
		if code, _ := patch(settings); code != http.StatusBadRequest {
			t.Fatalf("bad create-form %v: code=%d, want 400", settings, code)
		}
	}

	// Failed writes leave the stored setting intact.
	ws, err := testHandler.Queries.GetWorkspace(ctx, parseUUID(wsID))
	if err != nil {
		t.Fatal(err)
	}
	var storedMap map[string]any
	_ = json.Unmarshal(ws.Settings, &storedMap)
	if got, _ := storedMap[IssueCreateFormKey].([]any); len(got) != 2 {
		t.Fatalf("rejected write changed stored setting: %v", storedMap)
	}

	// Empty array clears to the default form; null removes the key.
	code, stored = patch(map[string]any{IssueCreateFormKey: []any{}})
	if code != http.StatusOK {
		t.Fatalf("empty create-form: code=%d", code)
	}
	if got, ok := stored[IssueCreateFormKey].([]any); !ok || len(got) != 0 {
		t.Fatalf("empty create-form not stored as []: %v", stored[IssueCreateFormKey])
	}
	code, stored = patch(map[string]any{IssueCreateFormKey: nil})
	if code != http.StatusOK {
		t.Fatalf("null removal: code=%d", code)
	}
	if _, exists := stored[IssueCreateFormKey]; exists {
		t.Fatalf("null did not remove setting: %v", stored)
	}
	if stored["co_authored_by_enabled"] != false {
		t.Fatalf("null removal clobbered other keys: %v", stored)
	}
}
