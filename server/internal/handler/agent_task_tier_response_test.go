package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestTierNameIndex pins the pure id -> name mapping that batch hydration
// relies on. A missing tier must simply be absent from the map so the
// caller's zero-value TierName survives (M-660).
func TestTierNameIndex(t *testing.T) {
	const (
		tierA = "11111111-1111-1111-1111-111111111111"
		tierB = "22222222-2222-2222-2222-222222222222"
	)
	names := tierNameIndex([]db.ModelTier{
		{ID: parseUUID(tierA), Name: "gemini-4-neon"},
		{ID: parseUUID(tierB), Name: "opus-deep"},
	})
	if got := names[tierA]; got != "gemini-4-neon" {
		t.Errorf("names[%s] = %q, want gemini-4-neon", tierA, got)
	}
	if got := names[tierB]; got != "opus-deep" {
		t.Errorf("names[%s] = %q, want opus-deep", tierB, got)
	}
	if len(names) != 2 {
		t.Errorf("map size = %d, want 2: %v", len(names), names)
	}
	if got, ok := names["33333333-3333-3333-3333-333333333333"]; ok {
		t.Errorf("unknown tier resolved to %q", got)
	}
}

// TestListAgentTasksSerializesTierRunFields pins the M-660 wire contract for
// a tiered run: the tier's name is hydrated at read time (so a rename shows
// immediately), the quality signals the run's TierBadge reads are serialized,
// and the stamped model is present. A deleted tier keeps tier_id and
// model_override so the UI can still name the run, but drops tier_name.
func TestListAgentTasksSerializesTierRunFields(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	agentID := createHandlerTestAgent(t, "AgentTaskTierRun", []byte("[]"))

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "gemini-4-neon",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	tieredTask := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id":              handlerTestRuntimeID(t),
		"status":                  "completed",
		"tier_id":                 tierID,
		"tier_explicit":           true,
		"tier_quality_fallback":   true,
		"tier_quality_unverified": true,
		"model_override":          "gemini-4-neon",
	})
	plainTask := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": handlerTestRuntimeID(t),
		"status":     "completed",
	})

	list := func() map[string]AgentTaskResponse {
		t.Helper()
		req := newRequest(http.MethodGet, "/api/agents/"+agentID+"/tasks", nil)
		req = withURLParam(req, "id", agentID)
		var resp []AgentTaskResponse
		testutil.Call(t, testHandler.ListAgentTasks, req).Want(http.StatusOK).JSON(&resp)
		byID := make(map[string]AgentTaskResponse, len(resp))
		for _, task := range resp {
			byID[task.ID] = task
		}
		return byID
	}

	byID := list()
	tiered, ok := byID[tieredTask]
	if !ok {
		t.Fatalf("tiered task %s missing from response", tieredTask)
	}
	if tiered.TierName != "gemini-4-neon" {
		t.Errorf("tier_name = %q, want gemini-4-neon", tiered.TierName)
	}
	if tiered.TierID != tierID {
		t.Errorf("tier_id = %q, want %q", tiered.TierID, tierID)
	}
	if !tiered.TierExplicit {
		t.Error("tier_explicit = false, want true")
	}
	if !tiered.TierQualityFallback {
		t.Error("tier_quality_fallback = false, want true")
	}
	if !tiered.TierQualityUnverified {
		t.Error("tier_quality_unverified = false, want true")
	}
	if tiered.ModelOverride != "gemini-4-neon" {
		t.Errorf("model_override = %q, want gemini-4-neon", tiered.ModelOverride)
	}

	plain, ok := byID[plainTask]
	if !ok {
		t.Fatalf("plain task %s missing from response", plainTask)
	}
	if plain.TierName != "" || plain.TierID != "" || plain.ModelOverride != "" {
		t.Errorf("plain run serialised tier/model fields: name=%q id=%q model=%q",
			plain.TierName, plain.TierID, plain.ModelOverride)
	}
	if plain.TierQualityFallback || plain.TierQualityUnverified {
		t.Errorf("plain run serialised quality flags: fallback=%v unverified=%v",
			plain.TierQualityFallback, plain.TierQualityUnverified)
	}

	// A rename is visible on the next read: tier_name is not stored on the row.
	if _, err := testPool.Exec(ctx, `UPDATE model_tier SET name = $1 WHERE id = $2`, "gemini-4-neon-renamed", tierID); err != nil {
		t.Fatalf("rename tier: %v", err)
	}
	if got := list()[tieredTask].TierName; got != "gemini-4-neon-renamed" {
		t.Errorf("tier_name after rename = %q, want gemini-4-neon-renamed", got)
	}

	// Deleting the tier drops only the name; the id and stamped model stay so
	// the client can fall back without losing which run this was.
	if _, err := testPool.Exec(ctx, `DELETE FROM model_tier WHERE id = $1`, tierID); err != nil {
		t.Fatalf("delete tier: %v", err)
	}
	deleted := list()[tieredTask]
	if deleted.TierName != "" {
		t.Errorf("tier_name after delete = %q, want empty", deleted.TierName)
	}
	if deleted.TierID != tierID {
		t.Errorf("tier_id after delete = %q, want %q", deleted.TierID, tierID)
	}
	if deleted.ModelOverride != "gemini-4-neon" {
		t.Errorf("model_override after delete = %q, want gemini-4-neon", deleted.ModelOverride)
	}
}

// TestHydrateTaskTierNamesSkipsUntieredPage guards the "no query at all"
// half of the hydration contract. The handler is given a nil Queries, so any
// attempt to read the tier catalog panics: an untiered page (and a page with
// no workspace) must return without touching the database, which is what
// keeps list endpoints free of per-row or needless queries (M-660).
func TestHydrateTaskTierNamesSkipsUntieredPage(t *testing.T) {
	h := &Handler{}

	untiered := []AgentTaskResponse{{ID: "a"}, {ID: "b"}}
	h.hydrateTaskTierNames(context.Background(), "11111111-1111-1111-1111-111111111111", untiered)
	for _, row := range untiered {
		if row.TierName != "" {
			t.Errorf("untiered run %s got tier_name %q", row.ID, row.TierName)
		}
	}

	// A tiered row without a workspace id has no catalog to read either.
	tiered := []AgentTaskResponse{{ID: "c", TierID: "22222222-2222-2222-2222-222222222222"}}
	h.hydrateTaskTierNames(context.Background(), "", tiered)
	if tiered[0].TierName != "" {
		t.Errorf("tiered run without workspace got tier_name %q", tiered[0].TierName)
	}
}

// TestUntieredRunOmitsTierKeysFromJSON pins the omitempty half of the
// contract: a plain Agent run must not serialise tier_name or the quality
// flags, so existing clients see the same payload they always did.
func TestUntieredRunOmitsTierKeysFromJSON(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentID := createHandlerTestAgent(t, "AgentTaskUntieredJSON", []byte("[]"))
	dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id": handlerTestRuntimeID(t),
		"status":     "completed",
	})

	req := newRequest(http.MethodGet, "/api/agents/"+agentID+"/tasks", nil)
	req = withURLParam(req, "id", agentID)
	w := testutil.Call(t, testHandler.ListAgentTasks, req).Want(http.StatusOK)

	var raw []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw list: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("untiered run list unexpectedly empty")
	}
	for _, task := range raw {
		for _, key := range []string{"tier_name", "tier_quality_fallback", "tier_quality_unverified"} {
			if _, present := task[key]; present {
				t.Errorf("untiered run serialises %s: %v", key, task[key])
			}
		}
	}
}
