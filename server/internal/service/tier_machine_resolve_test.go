package service

// M-1190: machine_runtime_limit must steer resolver spillover and stale-stamp
// rescue. Both paths count the machine's active and queued rows, so a full
// machine pushes a task to a tier on another machine. The MmxSharedConfig flag
// turns the machine cap off and restores the runtime-only formula.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// machineCapFlags serves the MmxSharedConfig flag with the given default.
func machineCapFlags(enabled bool) *featureflag.Service {
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxSharedConfig, featureflag.Rule{Default: enabled})
	return featureflag.NewService(provider)
}

// putRuntimeOnSharedMachine moves rtID onto a dedicated owner + daemon machine
// and caps that machine at limit. Runtimes that keep daemon_id NULL stay
// unbounded, so the other tier is free to spill into.
func putRuntimeOnSharedMachine(t *testing.T, f *tierFailoverFixture, rtID string, limit int32) {
	t.Helper()
	ctx := context.Background()
	daemon := fmt.Sprintf("m1190-daemon-%d", time.Now().UnixNano())
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET owner_id = $2, daemon_id = $3, status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
		util.MustParseUUID(rtID), f.fx.UserID, daemon); err != nil {
		t.Fatalf("place runtime on machine: %v", err)
	}
	target, err := f.q.GetMMXMachineRuntimeTarget(ctx, util.MustParseUUID(rtID))
	if err != nil {
		t.Fatalf("load machine target: %v", err)
	}
	ownerID := util.UUIDToString(target.OwnerID)
	if err := f.q.UpsertMMXMachineRuntimeLimit(ctx, db.UpsertMMXMachineRuntimeLimitParams{
		OwnerID:       ownerID,
		DaemonID:      daemon,
		RuntimeKey:    target.RuntimeKey,
		MaxConcurrent: limit,
	}); err != nil {
		t.Fatalf("set machine limit: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(),
			`DELETE FROM machine_runtime_limit WHERE owner_id = $1 AND daemon_id = $2 AND runtime_key = $3`,
			ownerID, daemon, target.RuntimeKey)
	})
}

// insertUntieredRunning adds a running, non-tiered task on rtID. It occupies
// one machine slot without touching any tier member quota.
func insertUntieredRunning(t *testing.T, f *tierFailoverFixture, rtID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, 'running', 0, 1, 1)`,
		f.agentID, util.MustParseUUID(rtID)); err != nil {
		t.Fatalf("insert running blocker: %v", err)
	}
}

// TestResolveAgentTier_MachineCapSpillsToNextTier: tier A's runtime sits on a
// machine whose single slot is taken, so resolution spills to tier B on an
// unbounded machine. With the flag off the runtime-only formula keeps tier A.
func TestResolveAgentTier_MachineCapSpillsToNextTier(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierB)); err != nil {
		t.Fatalf("clear tier B members: %v", err)
	}
	seedTierMember(t, f.q, f.tierA, f.rtA, "opencode", "model-a", 0, 2)
	seedTierMember(t, f.q, f.tierB, f.rtB, "opencode", "model-b", 0, 2)

	putRuntimeOnSharedMachine(t, f, f.rtA, 1)
	insertUntieredRunning(t, f, f.rtA)

	res, err := f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve with machine cap: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierB {
		t.Fatalf("machine full: tier = %s, want spill to %s", got, f.tierB)
	}
	if got := util.UUIDToString(res.runtimeID); got != f.rtB {
		t.Errorf("machine full: runtime = %s, want %s", got, f.rtB)
	}

	f.svc.FeatureFlags = machineCapFlags(false)
	res, err = f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve with flag off: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierA {
		t.Fatalf("flag off: tier = %s, want %s (machine cap ignored)", got, f.tierA)
	}
}

// TestRestampStaleStampedTierTask_MachineCapMovesToFreeTier: a stale row on
// tier A's runtime is rescued to tier B once the machine's slot is taken by a
// running task. The flag-off run keeps the row in place.
func TestRestampStaleStampedTierTask_MachineCapMovesToFreeTier(t *testing.T) {
	ctx := context.Background()
	f := staleMoveFixture(t, nil)

	var memberA, memberB pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierB)).Scan(&memberB); err != nil {
		t.Fatalf("load member B: %v", err)
	}

	putRuntimeOnSharedMachine(t, f, f.rtA, 1)
	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)

	moved := f.svc.RestampStaleStampedTierTasks(ctx)
	if len(moved) != 1 {
		t.Fatalf("machine full: sweep moved %d rows, want 1", len(moved))
	}
	if got := util.UUIDToString(moved[0].ID); got != util.UUIDToString(staleID) {
		t.Fatalf("moved task = %s, want %s", got, util.UUIDToString(staleID))
	}
	if got := util.UUIDToString(moved[0].TierID); got != f.tierB {
		t.Errorf("moved tier = %s, want %s", got, f.tierB)
	}
	if got := util.UUIDToString(moved[0].RuntimeID); got != f.rtB {
		t.Errorf("moved runtime = %s, want %s", got, f.rtB)
	}
	if got := util.UUIDToString(moved[0].TierMemberID); got != util.UUIDToString(memberB) {
		t.Errorf("moved member = %s, want %s", got, util.UUIDToString(memberB))
	}

	// Flag off: the runtime-only formula still sees free slots on rtA, so the
	// stale row stays where it is.
	f.svc.FeatureFlags = machineCapFlags(false)
	staleOff := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)
	movedOff := f.svc.RestampStaleStampedTierTasks(ctx)
	for _, row := range movedOff {
		if util.UUIDToString(row.ID) == util.UUIDToString(staleOff) {
			t.Fatalf("flag off: stale row moved to runtime %s, want it to stay on %s", util.UUIDToString(row.RuntimeID), f.rtA)
		}
	}
}

// TestCapFreeByMachineRuntime_FlagOffReturnsRuntimeFree needs no database: with
// the flag off the helper returns before it touches the queries.
func TestCapFreeByMachineRuntime_FlagOffReturnsRuntimeFree(t *testing.T) {
	got, err := capFreeByMachineRuntime(context.Background(), machineCapFlags(false), nil, db.AgentRuntime{}, pgtype.UUID{}, 5)
	if err != nil {
		t.Fatalf("cap free with flag off: %v", err)
	}
	if got != 5 {
		t.Fatalf("cap free with flag off = %d, want 5 (runtime-only formula)", got)
	}
}
