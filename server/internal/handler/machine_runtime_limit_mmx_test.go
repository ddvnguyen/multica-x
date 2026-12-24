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
