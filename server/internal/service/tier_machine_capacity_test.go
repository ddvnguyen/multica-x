package service

// M-1190: resolve-time capacity must respect machine_runtime_limit. The limit is
// shared by every workspace and every agent (tiered or not) on one owner +
// daemon + runtime_key, and it counts queued rows as well as active ones.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestMachineRuntimeFreeSlots_CountsQueuedAndNonTieredRows(t *testing.T) {
	f := newMachineLimitTestFixture(t)
	ctx := context.Background()
	f.setMachineLimit(t, 3)

	rtA, err := f.q.GetAgentRuntime(ctx, f.rtA)
	if err != nil {
		t.Fatalf("load runtime A: %v", err)
	}

	// The fixture queues one row per workspace on this machine (taskA on rtA,
	// taskB on rtB). Limit 3 with two queued rows leaves one slot.
	free, bounded, err := machineRuntimeFreeSlots(ctx, f.q, rtA, pgtype.UUID{})
	if err != nil {
		t.Fatalf("machine free slots: %v", err)
	}
	if !bounded || free != 1 {
		t.Fatalf("free = %d bounded=%v, want 1 bounded", free, bounded)
	}

	// The stale-stamp sweep evaluates a queued row against its own stamp, so
	// excluding taskA itself frees that row's slot (M-1009 self-count).
	free, _, err = machineRuntimeFreeSlots(ctx, f.q, rtA, util.MustParseUUID(f.taskA))
	if err != nil {
		t.Fatalf("machine free slots excluding taskA: %v", err)
	}
	if free != 2 {
		t.Fatalf("free excluding taskA = %d, want 2", free)
	}

	// A running non-tiered task (no tier stamp) on the other workspace's runtime
	// counts against the same machine cap, so the machine is now full.
	f.fx.Task(t, util.UUIDToString(f.agentB), testutil.Cols{
		"runtime_id": util.UUIDToString(f.rtB),
		"status":     "running",
	})
	free, _, err = machineRuntimeFreeSlots(ctx, f.q, rtA, pgtype.UUID{})
	if err != nil {
		t.Fatalf("machine free slots after running task: %v", err)
	}
	if free != 0 {
		t.Fatalf("free after running task = %d, want 0", free)
	}

	// capFreeByMachineRuntime clamps a runtime-level free count to the machine
	// remainder and never reports a negative or positive count past the cap.
	got, err := capFreeByMachineRuntime(ctx, f.svc.FeatureFlags, f.q, rtA, pgtype.UUID{}, 5)
	if err != nil {
		t.Fatalf("cap free: %v", err)
	}
	if got != 0 {
		t.Fatalf("capped free = %d, want 0 (machine full)", got)
	}
	got, err = capFreeByMachineRuntime(ctx, f.svc.FeatureFlags, f.q, rtA, pgtype.UUID{}, 0)
	if err != nil || got != 0 {
		t.Fatalf("capped free for zero input = %d, %v; want 0, nil", got, err)
	}
}
