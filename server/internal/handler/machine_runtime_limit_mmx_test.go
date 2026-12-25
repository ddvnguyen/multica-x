package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type machineLimitFixture struct {
	ownerID    string
	plainID    string
	wsA        string
	wsB        string
	runtimeA   string
	runtimeB   string
	daemonID   string
	runtimeKey string
}

func newMachineLimitFixture(t *testing.T) machineLimitFixture {
	t.Helper()
	ownerID := newSharedTestUser(t)
	wsA := newSharedWorkspace(t, ownerID, "owner")
	wsB := newSharedWorkspace(t, ownerID, "owner")
	plainID := newSharedTestUser(t)
	dbfx.Member(t, wsA, plainID, "member")
	dbfx.Member(t, wsB, plainID, "member")
	daemonID := "machine-limit-" + uuid.NewString()
	provider := "machine_limit_test"
	insertRuntime := func(wsID string) string {
		return dbfx.Insert(t, "agent_runtime", testutil.Cols{
			"workspace_id": wsID,
			"daemon_id":    daemonID,
			"name":         "Machine Limit Runtime",
			"runtime_mode": "local",
			"provider":     provider,
			"status":       "online",
			"device_info":  "",
			"metadata":     testutil.Raw("'{}'::jsonb"),
			"last_seen_at": testutil.Raw("now()"),
			"visibility":   "private",
			"owner_id":     ownerID,
		})
	}
	f := machineLimitFixture{
		ownerID:    ownerID,
		plainID:    plainID,
		wsA:        wsA,
		wsB:        wsB,
		daemonID:   daemonID,
		runtimeKey: "provider:" + provider,
	}
	f.runtimeA = insertRuntime(wsA)
	f.runtimeB = insertRuntime(wsB)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM machine_runtime_limit WHERE owner_id = $1 AND daemon_id = $2 AND runtime_key = $3`,
			ownerID, daemonID, f.runtimeKey)
	})
	return f
}

func machineLimitRequest(actorID, method, runtimeID string, body any) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := newRequestAs(actorID, method, "/api/runtimes/"+runtimeID+"/machine-limit", body)
	req = withURLParam(req, "runtimeId", runtimeID)
	if method == http.MethodGet {
		testHandler.GetMachineRuntimeLimitMMX(w, req)
	} else {
		testHandler.UpdateMachineRuntimeLimitMMX(w, req)
	}
	return w
}

func decodeMachineLimitResponse(t *testing.T, w *httptest.ResponseRecorder) machineRuntimeLimitResponse {
	t.Helper()
	var resp machineRuntimeLimitResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode machine limit response: %v (body %s)", err, w.Body.String())
	}
	return resp
}

func TestMachineRuntimeLimit_SharedAcrossWorkspaces(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, true)
	f := newMachineLimitFixture(t)

	// Both runtimes on the machine share the same owner + daemon + provider key.
	w := machineLimitRequest(f.ownerID, http.MethodGet, f.runtimeA, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET runtime A: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp := decodeMachineLimitResponse(t, w)
	if !resp.Supported || resp.MaxConcurrent != nil || !resp.Shared || resp.Workspaces != 2 {
		t.Fatalf("initial machine limit = %+v, want supported, null limit, shared across 2 workspaces", resp)
	}
	if resp.RuntimeKey != f.runtimeKey || resp.DaemonID != f.daemonID {
		t.Fatalf("machine identity = (%q,%q), want (%q,%q)", resp.RuntimeKey, resp.DaemonID, f.runtimeKey, f.daemonID)
	}

	w = machineLimitRequest(f.ownerID, http.MethodPatch, f.runtimeA, map[string]any{"max_concurrent": 1})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH runtime A: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp = decodeMachineLimitResponse(t, w)
	if resp.MaxConcurrent == nil || *resp.MaxConcurrent != 1 {
		t.Fatalf("PATCH response max_concurrent = %v, want 1", resp.MaxConcurrent)
	}

	// The sibling runtime in another workspace reports the same shared limit.
	w = machineLimitRequest(f.ownerID, http.MethodGet, f.runtimeB, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET runtime B: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp = decodeMachineLimitResponse(t, w)
	if resp.MaxConcurrent == nil || *resp.MaxConcurrent != 1 {
		t.Fatalf("runtime B max_concurrent = %v, want shared 1", resp.MaxConcurrent)
	}

	for _, body := range []any{
		map[string]any{},
		map[string]any{"max_concurrent": 0},
		map[string]any{"max_concurrent": 51},
		map[string]any{"max_concurrent": "2"},
	} {
		w = machineLimitRequest(f.ownerID, http.MethodPatch, f.runtimeB, body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid PATCH %v: expected 400, got %d: %s", body, w.Code, w.Body.String())
		}
	}

	w = machineLimitRequest(f.plainID, http.MethodPatch, f.runtimeB, map[string]any{"max_concurrent": 2})
	if w.Code != http.StatusForbidden {
		t.Fatalf("plain member PATCH: expected 403, got %d: %s", w.Code, w.Body.String())
	}

	adminID := newSharedTestUser(t)
	dbfx.Member(t, f.wsA, adminID, "admin")
	w = machineLimitRequest(adminID, http.MethodPatch, f.runtimeA, map[string]any{"max_concurrent": 2})
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner admin PATCH: expected 403, got %d: %s", w.Code, w.Body.String())
	}
	w = machineLimitRequest(f.ownerID, http.MethodGet, f.runtimeA, nil)
	if resp = decodeMachineLimitResponse(t, w); resp.MaxConcurrent == nil || *resp.MaxConcurrent != 1 {
		t.Fatalf("machine limit after rejected admin PATCH = %v, want 1", resp.MaxConcurrent)
	}

	w = machineLimitRequest(f.ownerID, http.MethodPatch, f.runtimeA, map[string]any{"max_concurrent": nil})
	if w.Code != http.StatusOK {
		t.Fatalf("clear machine limit: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp = decodeMachineLimitResponse(t, w)
	if resp.MaxConcurrent != nil {
		t.Fatalf("cleared machine limit = %v, want null", resp.MaxConcurrent)
	}
	w = machineLimitRequest(f.ownerID, http.MethodGet, f.runtimeB, nil)
	if resp = decodeMachineLimitResponse(t, w); resp.MaxConcurrent != nil {
		t.Fatalf("runtime B after clear = %v, want null", resp.MaxConcurrent)
	}

	// Flag off hides the endpoint entirely.
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, false)
	w = machineLimitRequest(f.ownerID, http.MethodGet, f.runtimeB, nil)
	if w.Code != http.StatusNotFound {
		t.Fatalf("GET with flag off: expected 404, got %d: %s", w.Code, w.Body.String())
	}
	w = machineLimitRequest(f.ownerID, http.MethodPatch, f.runtimeB, map[string]any{"max_concurrent": 2})
	if w.Code != http.StatusNotFound {
		t.Fatalf("PATCH with flag off: expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMachineRuntimeLimit_CustomProfileKeySharedAcrossWorkspaces(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, true)
	ownerID := newSharedTestUser(t)
	wsA := newSharedWorkspace(t, ownerID, "owner")
	wsB := newSharedWorkspace(t, ownerID, "owner")
	daemonID := "machine-profile-limit-" + uuid.NewString()
	name := "profile-limit-runtime-" + uuid.NewString()[:8]
	sourceID := insertSharedProfile(t, wsA, ownerID, name, daemonID, `'[]'::jsonb`, "")
	copyID := insertSharedProfile(t, wsB, ownerID, name, daemonID, `'[]'::jsonb`, "", testutil.Cols{
		"source_profile_id": sourceID,
		"is_shared_copy":    true,
	})
	insertRuntime := func(wsID, profileID string) string {
		return dbfx.Insert(t, "agent_runtime", testutil.Cols{
			"workspace_id": wsID,
			"daemon_id":    daemonID,
			"name":         name,
			"runtime_mode": "local",
			"provider":     "codex",
			"profile_id":   profileID,
			"status":       "online",
			"device_info":  "",
			"metadata":     testutil.Raw("'{}'::jsonb"),
			"last_seen_at": testutil.Raw("now()"),
			"visibility":   "private",
			"owner_id":     ownerID,
		})
	}
	runtimeA := insertRuntime(wsA, sourceID)
	runtimeB := insertRuntime(wsB, copyID)
	key := "profile:" + sourceID
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM machine_runtime_limit WHERE owner_id = $1 AND daemon_id = $2 AND runtime_key = $3`,
			ownerID, daemonID, key)
	})

	w := machineLimitRequest(ownerID, http.MethodGet, runtimeB, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET copied profile runtime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp := decodeMachineLimitResponse(t, w)
	if !resp.Supported || resp.RuntimeKey != key || !resp.Shared || resp.Workspaces != 2 {
		t.Fatalf("copied profile machine identity = %+v, want supported, key %q, shared across 2 workspaces", resp, key)
	}

	w = machineLimitRequest(ownerID, http.MethodPatch, runtimeA, map[string]any{"max_concurrent": 2})
	if w.Code != http.StatusOK {
		t.Fatalf("PATCH source profile runtime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	w = machineLimitRequest(ownerID, http.MethodGet, runtimeB, nil)
	if resp = decodeMachineLimitResponse(t, w); resp.MaxConcurrent == nil || *resp.MaxConcurrent != 2 {
		t.Fatalf("copied profile runtime limit = %v, want shared 2", resp.MaxConcurrent)
	}
}

func TestMachineRuntimeLimit_CloudRuntimeUnsupported(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, true)
	runtimeID, runtimeOwnerID, _ := runtimeVisibilityFixture(t)
	w := machineLimitRequest(runtimeOwnerID, http.MethodGet, runtimeID, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET cloud runtime: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	resp := decodeMachineLimitResponse(t, w)
	if resp.Supported || resp.MaxConcurrent != nil {
		t.Fatalf("cloud runtime machine limit = %+v, want unsupported/null", resp)
	}
	w = machineLimitRequest(runtimeOwnerID, http.MethodPatch, runtimeID, map[string]any{"max_concurrent": 1})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("PATCH cloud runtime: expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func createMachineLimitTier(t *testing.T, wsID, actorID, runtimeID, name, model string) ModelTierResponse {
	t.Helper()
	var tier ModelTierResponse
	testutil.Call(t, testHandler.CreateModelTier, withURLParam(
		newRequestAs(actorID, http.MethodPost, "/api/workspaces/"+wsID+"/tiers", map[string]any{
			"name":       name,
			"provider":   "machine_limit_test",
			"model":      model,
			"runtime_id": runtimeID,
		}),
		"id", wsID)).Want(http.StatusCreated).JSON(&tier)
	return tier
}

func clearMachineLimitCooldown(t *testing.T, actorID, wsID, tierID string) *httptest.ResponseRecorder {
	t.Helper()
	req := withURLParams(newRequestAs(actorID, http.MethodPost, "/x", nil),
		"id", wsID, "tierId", tierID)
	return testutil.Call(t, testHandler.ClearModelTierCooldown, req).ResponseRecorder
}

func addMachineLimitTierMember(t *testing.T, wsID, actorID, tierID, runtimeID, model string) {
	t.Helper()
	testutil.Call(t, testHandler.CreateModelTierMember, withURLParams(
		newRequestAs(actorID, http.MethodPost, "/api/workspaces/"+wsID+"/tiers/"+tierID+"/members", map[string]any{
			"runtime_id": runtimeID,
			"model":      model,
			"provider":   "machine_limit_test",
		}),
		"id", wsID, "tierId", tierID)).Want(http.StatusCreated)
}

// A clear by the runtime owner drops cooldown rows across every tier/member on
// the same machine runtime key + model, including another tier in the same
// workspace; a non-owner admin's clear only reaches rows in their workspace.
func TestMachineRuntimeLimit_ClearCooldownScope(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, true)
	f := newMachineLimitFixture(t)
	const model = "machine-clear-shared-model"
	tierA := createMachineLimitTier(t, f.wsA, f.ownerID, f.runtimeA, "ml-clear-a", model)
	tierA2 := createMachineLimitTier(t, f.wsA, f.ownerID, f.runtimeA, "ml-clear-a2", model)
	tierB := createMachineLimitTier(t, f.wsB, f.ownerID, f.runtimeB, "ml-clear-b", model)
	tierB2 := createMachineLimitTier(t, f.wsB, f.ownerID, f.runtimeB, "ml-clear-b2", model)
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM model_tier_member WHERE tier_id IN (SELECT id FROM model_tier WHERE workspace_id IN ($1, $2))`,
			f.wsA, f.wsB)
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM model_tier WHERE workspace_id IN ($1, $2)`, f.wsA, f.wsB)
	})
	all := []ModelTierResponse{tierA, tierA2, tierB, tierB2}
	armAll := func() {
		for _, tier := range all {
			armTierCooldown(t, tier.ID)
		}
	}
	assertCleared := func(tierIDs []string, cleared bool) {
		t.Helper()
		for _, id := range tierIDs {
			tierArmed, membersArmed := cooldownRows(t, id)
			if cleared && (tierArmed || membersArmed != 0) {
				t.Fatalf("tier %s still armed after clear: tier=%v members=%d", id, tierArmed, membersArmed)
			}
			if !cleared && (!tierArmed || membersArmed == 0) {
				t.Fatalf("tier %s unexpectedly cleared: tier=%v members=%d", id, tierArmed, membersArmed)
			}
		}
	}

	armAll()
	if rec := clearMachineLimitCooldown(t, f.ownerID, f.wsA, tierA.ID); rec.Code != http.StatusOK {
		t.Fatalf("owner clear = %d, want 200: %s", rec.Code, rec.Body)
	}
	assertCleared([]string{tierA.ID, tierA2.ID, tierB.ID, tierB2.ID}, true)
	until, err := testHandler.Queries.GetMMXMachineCooldownUntil(context.Background(), db.GetMMXMachineCooldownUntilParams{
		RuntimeID: parseUUID(f.runtimeA),
		Model:     model,
	})
	if err != nil {
		t.Fatalf("read machine cooldown after owner clear: %v", err)
	}
	if until.Valid {
		t.Fatalf("machine cooldown = %v after owner clear, want cleared", until)
	}

	adminID := newSharedTestUser(t)
	dbfx.Member(t, f.wsB, adminID, "admin")
	armAll()
	if rec := clearMachineLimitCooldown(t, adminID, f.wsB, tierB.ID); rec.Code != http.StatusOK {
		t.Fatalf("non-owner admin clear = %d, want 200: %s", rec.Code, rec.Body)
	}
	assertCleared([]string{tierB.ID, tierB2.ID}, true)
	assertCleared([]string{tierA.ID, tierA2.ID}, false)
}

// TestClearModelTierCooldown_CrossWorkspaceMachineScope verifies that when an
// owner clears a tier from one workspace, all members of that tier are cleared
// (tier-scoped), and then the machine-wide clear propagates to matching rows
// in other workspaces. The test creates a tier with two members on different
// runtimes and models, arms all cooldowns, clears from wsA, and verifies both
// members are cleared in wsA and the matching rows in wsB are cleared.
func TestClearModelTierCooldown_CrossWorkspaceMachineScope(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxSharedConfig, true)
	f := newMachineLimitFixture(t)

	// Create a tier in wsA with runtimeA and model "alpha".
	tierA := createMachineLimitTier(t, f.wsA, f.ownerID, f.runtimeA, "ml-cross-a", "alpha")

	// Add a second member to the same tier with a different model "beta".
	// We use runtimeA again because runtimeB is in wsB, not wsA, and the
	// handler validates that the runtime exists in the workspace.
	addMachineLimitTierMember(t, f.wsA, f.ownerID, tierA.ID, f.runtimeA, "beta")

	// Create a matching tier in wsB with runtimeB and model "alpha" to verify
	// cross-workspace propagation.
	tierB := createMachineLimitTier(t, f.wsB, f.ownerID, f.runtimeB, "ml-cross-b", "alpha")

	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM model_tier_member WHERE tier_id IN (SELECT id FROM model_tier WHERE workspace_id IN ($1, $2))`,
			f.wsA, f.wsB)
		_, _ = testPool.Exec(context.Background(),
			`DELETE FROM model_tier WHERE workspace_id IN ($1, $2)`, f.wsA, f.wsB)
	})

	// Arm cooldowns on both tiers.
	armTierCooldown(t, tierA.ID)
	armTierCooldown(t, tierB.ID)

	// Verify both tiers are armed before clear.
	tierAArmed, membersAArmed := cooldownRows(t, tierA.ID)
	if !tierAArmed || membersAArmed != 2 {
		t.Fatalf("tier A before clear: tier_armed=%v members_armed=%d, want true and 2", tierAArmed, membersAArmed)
	}
	tierBArmed, membersBArmed := cooldownRows(t, tierB.ID)
	if !tierBArmed || membersBArmed != 1 {
		t.Fatalf("tier B before clear: tier_armed=%v members_armed=%d, want true and 1", tierBArmed, membersBArmed)
	}

	// Owner clears tier A from wsA.
	if rec := clearMachineLimitCooldown(t, f.ownerID, f.wsA, tierA.ID); rec.Code != http.StatusOK {
		t.Fatalf("owner clear = %d, want 200: %s", rec.Code, rec.Body)
	}

	// Verify tier A is fully cleared (both members on alpha and beta).
	tierAArmed, membersAArmed = cooldownRows(t, tierA.ID)
	if tierAArmed || membersAArmed != 0 {
		t.Fatalf("tier A after clear: tier_armed=%v members_armed=%d, want false and 0", tierAArmed, membersAArmed)
	}

	// Verify tier B's member on "alpha" is cleared by the machine-wide propagation
	// (same runtime_key + model "alpha" across workspaces).
	tierBArmed, membersBArmed = cooldownRows(t, tierB.ID)
	if tierBArmed || membersBArmed != 0 {
		t.Fatalf("tier B after cross-workspace clear: tier_armed=%v members_armed=%d, want false and 0", tierBArmed, membersBArmed)
	}
}
