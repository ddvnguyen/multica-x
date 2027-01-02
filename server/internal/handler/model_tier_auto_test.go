package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-1330: new role rows default to min_difficulty 0 (Auto), the response omits
// min_difficulty when 0 so older min(1) clients still parse, explicit 1..5
// persists, and 0 / 6 are validated at the 0..5 bounds. The response also
// carries suggested_min_difficulty from the shared floor function.
func TestModelTier1330MinDifficultyAutoAPI(t *testing.T) {
	newTierTestEnv(t)

	rec := testutil.Call(t, testHandler.CreateModelTier, withURLParam(newRequest(
		http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tiers", map[string]any{
			"name": "m1330-auto", "provider": "p", "model": "m",
			"roles":       []string{"engineer"},
			"quality":     75,
			"cost":        "5",
			"quota_kinds": []string{},
		}), "id", testWorkspaceID)).ResponseRecorder
	if rec.Code != http.StatusCreated {
		t.Fatalf("create auto tier = %d: %s", rec.Code, rec.Body.String())
	}
	var raw struct {
		ID                     string           `json:"id"`
		SuggestedMinDifficulty *int             `json:"suggested_min_difficulty"`
		EmpiricalQuality       *int             `json:"empirical_quality"`
		RoleSettings           []map[string]any `json:"role_settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if len(raw.RoleSettings) != 1 {
		t.Fatalf("role_settings = %+v, want 1 row", raw.RoleSettings)
	}
	if _, present := raw.RoleSettings[0]["min_difficulty"]; present {
		t.Fatalf("Auto (0) response must omit min_difficulty, got %+v", raw.RoleSettings[0])
	}
	if raw.SuggestedMinDifficulty == nil || *raw.SuggestedMinDifficulty != 5 {
		t.Fatalf("paid quality 75 suggested_min_difficulty = %v, want 5 (frontier band)", raw.SuggestedMinDifficulty)
	}
	if raw.EmpiricalQuality != nil {
		t.Fatalf("empirical_quality = %v, want omitted with no samples", *raw.EmpiricalQuality)
	}

	// Explicit 1 persists and is returned.
	var updated ModelTierResponse
	testutil.Call(t, testHandler.UpdateModelTier, withURLParams(newRequest(
		http.MethodPut, "/x", map[string]any{
			"role_settings": []map[string]any{
				{"role": "engineer", "auto_pick": true, "min_difficulty": 1},
			},
		}), "id", testWorkspaceID, "tierId", raw.ID)).
		Want(http.StatusOK).JSON(&updated)
	if len(updated.RoleSettings) != 1 || updated.RoleSettings[0].MinDifficulty != 1 {
		t.Fatalf("explicit min_difficulty=1 role_settings = %+v", updated.RoleSettings)
	}

	// Out-of-range values are rejected.
	for _, bad := range []int{-1, 6} {
		testutil.Call(t, testHandler.UpdateModelTier, withURLParams(newRequest(
			http.MethodPut, "/x", map[string]any{
				"role_settings": []map[string]any{
					{"role": "engineer", "auto_pick": true, "min_difficulty": bad},
				},
			}), "id", testWorkspaceID, "tierId", raw.ID)).
			Want(http.StatusBadRequest)
	}

	// Explicit 0 clears back to Auto and is omitted from the response again.
	var reset ModelTierResponse
	testutil.Call(t, testHandler.UpdateModelTier, withURLParams(newRequest(
		http.MethodPut, "/x", map[string]any{
			"role_settings": []map[string]any{
				{"role": "engineer", "auto_pick": true, "min_difficulty": 0},
			},
		}), "id", testWorkspaceID, "tierId", raw.ID)).
		Want(http.StatusOK).JSON(&reset)
	if reset.RoleSettings[0].MinDifficulty != 0 {
		t.Fatalf("min_difficulty after reset = %d, want 0", reset.RoleSettings[0].MinDifficulty)
	}
	rec = testutil.Call(t, testHandler.ListModelTiers, withURLParam(
		newRequestAs(testUserID, http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/tiers?role=engineer", nil),
		"id", testWorkspaceID)).ResponseRecorder
	var listBody struct {
		Tiers []map[string]any `json:"tiers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listBody.Tiers) != 1 {
		t.Fatalf("list = %+v, want 1 tier", listBody.Tiers)
	}
	settings := listBody.Tiers[0]["role_settings"].([]any)
	if _, present := settings[0].(map[string]any)["min_difficulty"]; present {
		t.Fatalf("Auto list response must omit min_difficulty, got %+v", settings[0])
	}
	if _, present := listBody.Tiers[0]["suggested_min_difficulty"]; !present {
		t.Fatal("list response missing suggested_min_difficulty")
	}

	// Free tier quality 75 clamps to the Band 3 ceiling (2).
	free := mustCreateTier(t, map[string]any{
		"name": "m1330-free", "provider": "p", "model": "m",
		"roles": []string{"engineer"}, "quality": 75, "quota_kinds": []string{"free"},
	})
	if free.SuggestedMinDifficulty == nil || *free.SuggestedMinDifficulty != 2 {
		t.Fatalf("free quality 75 suggested_min_difficulty = %v, want 2", free.SuggestedMinDifficulty)
	}
}
