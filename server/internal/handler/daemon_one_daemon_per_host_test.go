package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func insertLocalRuntime(t *testing.T, device, daemonID, status string, ownerID string) string {
	t.Helper()
	ctx := context.Background()
	id := dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"daemon_id":    daemonID,
		"name":         "existing",
		"runtime_mode": "local",
		"provider":     "claude",
		"status":       status,
		"device_info":  device,
		"metadata":     testutil.Raw("'{}'::jsonb"),
		"last_seen_at": testutil.Raw("now()"),
		"owner_id":     ownerID,
	})
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM agent_runtime WHERE id = $1`, id) })
	return id
}

func TestDaemonRegister_RefusesSecondDaemonOnSameHost(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "dup-host", "existing-daemon", "online", testUserID)

	// CLI-shaped payload: legacy_daemon_ids is always non-empty on a real daemon.
	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id":      testWorkspaceID,
		"daemon_id":         "new-daemon",
		"device_name":       "dup-host",
		"legacy_daemon_ids": []string{"some-legacy-host", "some-legacy-host.local"},
		"runtimes": []map[string]any{
			{"name": "new-runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	w := httptest.NewRecorder()
	testHandler.DaemonRegister(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", w.Code, w.Body.String())
	}
}

func TestDaemonRegister_SameDaemonReregisterOK(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "same-host", "same-daemon", "online", testUserID)

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "same-daemon",
		"device_name":  "same-host",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_NewDaemonOKWhenOldOffline(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "offline-host", "old-daemon", "offline", testUserID)

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "new-daemon-offline",
		"device_name":  "offline-host",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_DifferentDeviceOK(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "device-a", "existing-daemon-b", "online", testUserID)

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "new-daemon-b",
		"device_name":  "device-b",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_ManagedCloudExempt(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	// cloud runtime on same device must not block a local daemon
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "cloud-daemon",
		"name":         "cloud",
		"runtime_mode": "cloud",
		"provider":     "claude",
		"status":       "online",
		"device_info":  "cloud-dev",
		"metadata":     testutil.Raw("'{}'::jsonb"),
		"last_seen_at": testutil.Raw("now()"),
	})

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "new-daemon-cloud",
		"device_name":  "cloud-dev",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online", "runtime_mode": "local"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_FlagAllowsSecond(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "flag-host", "existing-daemon-flag", "online", testUserID)

	old := testHandler.cfg.AllowSecondDaemonOnHost
	testHandler.cfg.AllowSecondDaemonOnHost = true
	t.Cleanup(func() { testHandler.cfg.AllowSecondDaemonOnHost = old })

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "new-daemon-flag",
		"device_name":  "flag-host",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_MigrationOldRowOnlineAllowed(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	insertLocalRuntime(t, "mig-host", "old-daemon-mig", "online", testUserID)

	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id":      testWorkspaceID,
		"daemon_id":         "new-daemon-mig",
		"device_name":       "mig-host",
		"legacy_daemon_ids": []string{"old-daemon-mig"},
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}

func TestDaemonRegister_OtherWorkspaceUnaffected(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	var otherWorkspaceID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO workspace (name, slug, description, issue_prefix)
		VALUES ('Other ws', 'other-ws-' || gen_random_uuid()::text, 'Foreign', 'OTH')
		RETURNING id
	`).Scan(&otherWorkspaceID); err != nil {
		t.Fatalf("insert workspace: %v", err)
	}
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM workspace WHERE id = $1`, otherWorkspaceID) })

	// existing online runtime in OTHER workspace, same device
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_runtime (workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, owner_id, last_seen_at)
		VALUES ($1, 'other-daemon', 'existing', 'local', 'claude', 'online', 'shared-dev', '{}'::jsonb, $2, now())
	`, otherWorkspaceID, testUserID); err != nil {
		t.Fatalf("insert runtime: %v", err)
	}

	// registering in testWorkspace with same device should succeed (other workspace unaffected)
	req := newOwnerDaemonRequest("POST", "/api/daemon/register", map[string]any{
		"workspace_id": testWorkspaceID,
		"daemon_id":    "new-daemon-otherws",
		"device_name":  "shared-dev",
		"runtimes": []map[string]any{
			{"name": "runtime", "type": "claude", "version": "1.0.0", "status": "online"},
		},
	})
	testutil.Call(t, testHandler.DaemonRegister, req).Want(http.StatusOK)
}
