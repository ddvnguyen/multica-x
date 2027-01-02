package handler

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestAssembleTaskMachineStatusNilTelemetry(t *testing.T) {
	if testPool == nil || testHandler == nil {
		t.Skip("no test database")
	}
	ctx := context.Background()
	rt, err := testHandler.Queries.GetAgentRuntime(ctx, parseUUID(testRuntimeID))
	if err != nil {
		t.Fatalf("get runtime: %v", err)
	}
	ws, err := testHandler.Queries.GetWorkspace(ctx, parseUUID(testWorkspaceID))
	if err != nil {
		t.Fatalf("get workspace: %v", err)
	}
	ms := testHandler.assembleTaskMachineStatus(ctx, rt, ws, "test-version", "test-commit")
	if ms == nil {
		t.Fatal("expected non-nil machine status")
	}
	if ms.RuntimeID != testRuntimeID {
		t.Errorf("runtime id = %q, want %q", ms.RuntimeID, testRuntimeID)
	}
	// nil telemetry must not crash and leaves host fields nil.
	if ms.DiskFreeGB != nil || ms.Load1 != nil || ms.MemAvailGB != nil {
		t.Errorf("expected nil host fields for nil telemetry, got %+v", ms)
	}
}

func TestPersistHostTelemetryThrottle(t *testing.T) {
	if testPool == nil || testHandler == nil {
		t.Skip("no test database")
	}
	ctx := context.Background()
	req := protocol.DaemonHeartbeatRequestPayload{}
	req.DiskFreeGB = float64Ptr(5.0)
	req.DiskMount = "/ws"
	req.Load1 = float64Ptr(0.1)
	req.MemAvailGB = float64Ptr(1.0)

	// First call persists.
	testHandler.persistHostTelemetry(ctx, testRuntimeID, req)
	rt, err := testHandler.Queries.GetAgentRuntime(ctx, parseUUID(testRuntimeID))
	if err != nil {
		t.Fatalf("get runtime: %v", err)
	}
	if len(rt.HostTelemetry) == 0 {
		t.Fatal("expected host_telemetry persisted")
	}
	var ht map[string]any
	if err := json.Unmarshal(rt.HostTelemetry, &ht); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if ht["disk_free_gb"] != 5.0 {
		t.Errorf("disk_free_gb = %v, want 5", ht["disk_free_gb"])
	}

	// Throttle: immediate second call with different value should be skipped.
	req.DiskFreeGB = float64Ptr(99.0)
	testHandler.persistHostTelemetry(ctx, testRuntimeID, req)
	rt2, _ := testHandler.Queries.GetAgentRuntime(ctx, parseUUID(testRuntimeID))
	var ht2 map[string]any
	_ = json.Unmarshal(rt2.HostTelemetry, &ht2)
	if ht2["disk_free_gb"] != 5.0 {
		t.Errorf("throttled write should not have persisted, got %v", ht2["disk_free_gb"])
	}
}

func float64Ptr(v float64) *float64 { return &v }
