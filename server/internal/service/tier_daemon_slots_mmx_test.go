package service

// M-1190: auto routing prefers a tier whose daemon can start the run now. The
// daemon reports how many runs it executes at once; the count against it spans
// every runtime the daemon serves.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
)

func TestDaemonSlots(t *testing.T) {
	for _, tc := range []struct {
		metadata string
		want     int64
	}{
		{``, 0},
		{`{}`, 0},
		{`not json`, 0},
		{`{"daemon_max_concurrent_tasks":"3"}`, 0},
		{`{"daemon_max_concurrent_tasks":-1}`, 0},
		{`{"daemon_max_concurrent_tasks":3,"version":"x"}`, 3},
	} {
		if got := daemonSlots([]byte(tc.metadata)); got != tc.want {
			t.Errorf("daemonSlots(%q) = %d, want %d", tc.metadata, got, tc.want)
		}
	}
}

// putRuntimeOnDaemon moves rtID onto a daemon that executes slots runs at once.
func putRuntimeOnDaemon(t *testing.T, f *tierFailoverFixture, rtID, daemon, provider string, slots int) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		UPDATE agent_runtime
		SET owner_id = $2, daemon_id = $3, provider = $4, status = 'online', last_seen_at = now(),
		    max_concurrent_tasks = NULL,
		    metadata = jsonb_build_object('daemon_max_concurrent_tasks', $5::int)
		WHERE id = $1`,
		util.MustParseUUID(rtID), f.fx.UserID, daemon, provider, slots); err != nil {
		t.Fatalf("place runtime on daemon: %v", err)
	}
}

// daemonSlotFixture gives tier A and tier B one two-slot member each, so member
// quota alone never fills them. It drops the stale-move fixture's blocker run so
// that each test decides what occupies a daemon.
func daemonSlotFixture(t *testing.T) (*tierFailoverFixture, string) {
	t.Helper()
	f := staleMoveFixture(t, nil)
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE agent_task_queue SET status = 'cancelled' WHERE agent_id = $1 AND status = 'running'`,
		f.agent.ID); err != nil {
		t.Fatalf("clear blocker run: %v", err)
	}
	return f, fmt.Sprintf("m1190-slots-%d", time.Now().UnixNano())
}

// A run on another runtime of the same daemon takes its only slot, so tier A
// spills to tier B even though tier A's own member and runtime are empty.
func TestResolveAgentTier_FullDaemonSpillsToNextTier(t *testing.T) {
	ctx := context.Background()
	f, daemon := daemonSlotFixture(t)
	sibling := f.fx.Runtime(t, "m1190 sibling runtime")
	putRuntimeOnDaemon(t, f, f.rtA, daemon, "dsh", 1)
	putRuntimeOnDaemon(t, f, sibling, daemon, "claude", 1)
	insertUntieredRunning(t, f, sibling)

	res, err := f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierB {
		t.Fatalf("daemon full: tier = %s, want spill to %s", got, f.tierB)
	}

	f.svc.FeatureFlags = machineCapFlags(false)
	res, err = f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve with flag off: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierA {
		t.Fatalf("flag off: tier = %s, want %s", got, f.tierA)
	}
}

// With every candidate on a full daemon the tier's own capacity decides, as
// before: the run is stamped and waits, it does not park.
func TestResolveAgentTier_AllDaemonsFullStillStamps(t *testing.T) {
	ctx := context.Background()
	f, daemon := daemonSlotFixture(t)
	putRuntimeOnDaemon(t, f, f.rtA, daemon+"-a", "dsh", 1)
	putRuntimeOnDaemon(t, f, f.rtB, daemon+"-b", "dsh", 1)
	insertUntieredRunning(t, f, f.rtA)
	insertUntieredRunning(t, f, f.rtB)

	res, err := f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierA {
		t.Fatalf("all full: tier = %s, want %s", got, f.tierA)
	}
}

// A run waiting on a local directory holds no daemon slot.
func TestResolveAgentTier_WaitingRunFreesDaemonSlot(t *testing.T) {
	ctx := context.Background()
	f, daemon := daemonSlotFixture(t)
	putRuntimeOnDaemon(t, f, f.rtA, daemon, "dsh", 1)
	if _, err := f.pool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, 'waiting_local_directory', 0, 1, 1)`,
		f.agentID, util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("insert waiting run: %v", err)
	}

	res, err := f.svc.resolveAgentTier(ctx, f.agent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != f.tierA {
		t.Fatalf("waiting run: tier = %s, want %s", got, f.tierA)
	}
}

// A row already queued behind a full daemon moves to a tier that can start it.
func TestRestampStaleStampedTierTask_FullDaemonMoves(t *testing.T) {
	ctx := context.Background()
	f, daemon := daemonSlotFixture(t)
	var memberA pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	putRuntimeOnDaemon(t, f, f.rtA, daemon, "dsh", 1)
	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)

	// Alone on the daemon the row is next to start, so it stays.
	for _, row := range f.svc.RestampStaleStampedTierTasks(ctx) {
		if util.UUIDToString(row.ID) == util.UUIDToString(staleID) {
			t.Fatalf("free daemon: stale row moved to runtime %s", util.UUIDToString(row.RuntimeID))
		}
	}

	insertUntieredRunning(t, f, f.rtA)
	moved := f.svc.RestampStaleStampedTierTasks(ctx)
	if len(moved) != 1 || util.UUIDToString(moved[0].ID) != util.UUIDToString(staleID) {
		t.Fatalf("daemon full: moved = %d rows, want the stale row", len(moved))
	}
	if got := util.UUIDToString(moved[0].RuntimeID); got != f.rtB {
		t.Errorf("moved runtime = %s, want %s", got, f.rtB)
	}
}

// A Role's auto pick takes the same preference.
func TestResolveRoleTier_FullDaemonSpills(t *testing.T) {
	ctx := context.Background()
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	full := s.runtime(t, "m1190 full rt")
	free := s.runtime(t, "m1190 free rt")
	if _, err := s.pool.Exec(ctx, `
		UPDATE agent_runtime
		SET daemon_id = $2, metadata = '{"daemon_max_concurrent_tasks": 1}'::jsonb
		WHERE id = $1`,
		full, fmt.Sprintf("m1190-role-%d", time.Now().UnixNano())); err != nil {
		t.Fatalf("place runtime on daemon: %v", err)
	}
	s.tier(t, "m1190-first", 0, full, []string{"engineer"}, false, i32(75))
	s.tier(t, "m1190-second", 1, free, []string{"engineer"}, false, i32(75))
	role := roleForPilot(t, s, "m1190 engineer role", "engineer")

	res, err := s.svc.resolveRoleTier(ctx, role, "engineer", pgtype.UUID{}, nil)
	if err != nil {
		t.Fatalf("role resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m1190-first" {
		t.Fatalf("free daemon: role resolved %q, want m1190-first", got)
	}

	busy := s.agentWithRole(t, "m1190 busy agent", full, "")
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, 'running', 0, 1, 1)`, busy.ID, full); err != nil {
		t.Fatalf("insert running blocker: %v", err)
	}
	res, err = s.svc.resolveRoleTier(ctx, role, "engineer", pgtype.UUID{}, nil)
	if err != nil {
		t.Fatalf("role resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m1190-second" {
		t.Fatalf("daemon full: role resolved %q, want m1190-second", got)
	}
}
