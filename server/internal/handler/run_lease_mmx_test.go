package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// TestStampRunLeaseMMX pins the M-1291 metadata-stamping contract: valid Go
// duration strings are stored verbatim, empty (older daemon) or unparseable
// values are skipped, and stamping never fails registration.
func TestStampRunLeaseMMX(t *testing.T) {
	cases := []struct {
		name      string
		slice     string
		grace     string
		wantSlice string // "" means the key must be absent
		wantGrace string
	}{
		{"valid durations stored verbatim", "45m", "15m", "45m", "15m"},
		{"daemon-default shapes stored verbatim", "30m0s", "10m0s", "30m0s", "10m0s"},
		{"zero durations stored", "0s", "0s", "0s", "0s"},
		{"legacy daemon sends nothing", "", "", "", ""},
		{"unparseable slice skipped", "abc", "15m", "", "15m"},
		{"unparseable grace skipped", "45m", "15minutes", "45m", ""},
		{"both unparseable skipped", "not-a-duration", "42", "", ""},
		{"negative duration stored verbatim", "-5m", "0s", "-5m", "0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			meta := map[string]any{}
			stampRunLeaseMMX(meta, tc.slice, tc.grace)
			checkStampRunLeaseKey(t, meta, RunLeaseSliceMetadataKey, tc.wantSlice)
			checkStampRunLeaseKey(t, meta, RunLeaseGraceMetadataKey, tc.wantGrace)
		})
	}
}

func checkStampRunLeaseKey(t *testing.T, meta map[string]any, key, want string) {
	t.Helper()
	got, present := meta[key]
	if want == "" {
		if present {
			t.Fatalf("%s = %v, want absent", key, got)
		}
		return
	}
	if !present || got != want {
		t.Fatalf("%s = %v (present=%v), want %q", key, got, present, want)
	}
}

// registerDaemonRuntimeMMX registers a single built-in runtime on the daemon
// route with optional extra top-level fields (run-lease durations for M-1291),
// mirroring registerRuntimeOnDaemon but letting each case choose its payload.
func registerDaemonRuntimeMMX(t *testing.T, daemonID, provider string, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    daemonID,
		"device_name":  daemonID, // unique: one-daemon-per-host guard keys on device
		"runtimes": []map[string]any{
			{"name": provider + " (host)", "type": provider, "version": "1.0.0", "status": "online"},
		},
	}
	for k, v := range extra {
		body[k] = v
	}
	w := httptest.NewRecorder()
	req := newOwnerDaemonRequest("POST", "/api/daemon/register", body)
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register %s: expected 200, got %d: %s", provider, w.Code, w.Body.String())
	}
	var resp map[string]any
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decode register response: %v", err)
	}
	runtimes, ok := resp["runtimes"].([]any)
	if !ok || len(runtimes) == 0 {
		t.Fatalf("register %s: no runtimes in response: %v", provider, resp)
	}
	return runtimes[0].(map[string]any)
}

// runtimeMetadataMMX reads a runtime row's metadata JSON back from the DB.
func runtimeMetadataMMX(t *testing.T, runtimeID string) map[string]any {
	t.Helper()
	var rawMeta []byte
	if err := testPool.QueryRow(context.Background(),
		`SELECT metadata FROM agent_runtime WHERE id = $1`, runtimeID).Scan(&rawMeta); err != nil {
		t.Fatalf("read metadata for runtime %s: %v", runtimeID, err)
	}
	var meta map[string]any
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		t.Fatalf("unmarshal metadata for runtime %s: %v", runtimeID, err)
	}
	return meta
}

// TestDaemonRegister_StampRunLeaseMMX verifies the register handler persists
// the daemon-advertised run-lease durations (M-1291) and stays compatible with
// older daemons that send nothing.
func TestDaemonRegister_StampRunLeaseMMX(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(),
			testutil.DeleteRuntimesWhere("daemon_id LIKE 'run-lease-mmx-%'"))
	})

	t.Run("explicit lease stamped verbatim", func(t *testing.T) {
		rt := registerDaemonRuntimeMMX(t, "run-lease-mmx-explicit", "claude", map[string]any{
			"run_lease_slice": "45m",
			"run_lease_grace": "15m",
		})
		meta := runtimeMetadataMMX(t, rt["id"].(string))
		if meta[RunLeaseSliceMetadataKey] != "45m" || meta[RunLeaseGraceMetadataKey] != "15m" {
			t.Fatalf("metadata = %v, want run_lease_slice=45m run_lease_grace=15m", meta)
		}
	})

	t.Run("legacy daemon leaves lease keys absent", func(t *testing.T) {
		rt := registerDaemonRuntimeMMX(t, "run-lease-mmx-legacy", "codex", nil)
		meta := runtimeMetadataMMX(t, rt["id"].(string))
		if _, ok := meta[RunLeaseSliceMetadataKey]; ok {
			t.Fatalf("legacy daemon stamped run_lease_slice: %v", meta)
		}
		if _, ok := meta[RunLeaseGraceMetadataKey]; ok {
			t.Fatalf("legacy daemon stamped run_lease_grace: %v", meta)
		}
	})

	t.Run("zero durations persisted", func(t *testing.T) {
		rt := registerDaemonRuntimeMMX(t, "run-lease-mmx-zero", "claude", map[string]any{
			"run_lease_slice": "0s",
			"run_lease_grace": "0s",
		})
		meta := runtimeMetadataMMX(t, rt["id"].(string))
		if meta[RunLeaseSliceMetadataKey] != "0s" || meta[RunLeaseGraceMetadataKey] != "0s" {
			t.Fatalf("metadata = %v, want both keys \"0s\"", meta)
		}
	})
}

// TestDaemonRegister_StampRunLeaseMMXFailedProfile covers the second stamp
// call site: the failed-custom-profile branch must carry the lease durations
// too, so the parity gate sees them on every row a daemon writes (M-1291).
func TestDaemonRegister_StampRunLeaseMMXFailedProfile(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	const daemonID = "run-lease-mmx-failed-profile"
	t.Cleanup(func() {
		testPool.Exec(context.Background(), testutil.DeleteRuntimesWhere("daemon_id = $1"), daemonID)
	})

	profileID := insertRuntimeProfileFixture(t, ctx, "Custom Codex Lease", "codex", "missing-codex-lease")
	dbfx.Exec(t, `UPDATE runtime_profile SET daemon_id = $1 WHERE id = $2`, daemonID, profileID)

	w := httptest.NewRecorder()
	req := newDaemonTokenRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id":    testWorkspaceID,
		"daemon_id":       daemonID,
		"device_name":     daemonID,
		"run_lease_slice": "45m",
		"run_lease_grace": "15m",
		"failed_profiles": []map[string]any{
			{"profile_id": profileID, "command_name": "missing-codex-lease", "reason": "command not found on PATH"},
		},
	}, testWorkspaceID, daemonID)
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register failed profile: expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var rawMeta []byte
	if err := testPool.QueryRow(ctx, `
		SELECT metadata FROM agent_runtime
		WHERE workspace_id = $1 AND daemon_id = $2 AND profile_id = $3
	`, testWorkspaceID, daemonID, profileID).Scan(&rawMeta); err != nil {
		t.Fatalf("read failed-profile metadata: %v", err)
	}
	var meta map[string]any
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		t.Fatalf("unmarshal failed-profile metadata: %v", err)
	}
	if meta[RunLeaseSliceMetadataKey] != "45m" || meta[RunLeaseGraceMetadataKey] != "15m" {
		t.Fatalf("failed-profile metadata = %v, want run_lease_slice=45m run_lease_grace=15m", meta)
	}
}
