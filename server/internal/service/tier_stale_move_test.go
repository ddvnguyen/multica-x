package service

// M-897: a queued task stamped on a full runtime moves to a tier with a free
// slot on another runtime once it waited past the bounded park window.
// A fresh row, or a row whose stamp still has capacity, stays put.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func staleMoveFixture(t *testing.T, rtACap *int32) *tierFailoverFixture {
	t.Helper()
	ctx := context.Background()
	f := newTierFailoverFixture(t)

	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierB)); err != nil {
		t.Fatalf("clear tier B members: %v", err)
	}
	memberA := seedTierMember(t, f.q, f.tierA, f.rtA, "opencode", "model-a", 0, 2)
	memberB := seedTierMember(t, f.q, f.tierB, f.rtB, "opencode", "model-b", 0, 2)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier_member WHERE id IN ($1, $2)`, memberA.ID, memberB.ID)
	})

	// rtA (dsh-like) is capped and busy; rtB (opencode-like) is free.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = $2 WHERE id = $1`,
		util.MustParseUUID(f.rtA), rtACap); err != nil {
		t.Fatalf("ready runtime A: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `UPDATE agent_runtime SET max_concurrent_tasks = NULL WHERE id = $1`, util.MustParseUUID(f.rtA))
	})
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
		util.MustParseUUID(f.rtB)); err != nil {
		t.Fatalf("ready runtime B: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent SET max_concurrent_tasks = 10 WHERE id = $1`, f.agent.ID); err != nil {
		t.Fatalf("set agent concurrency: %v", err)
	}
	// One running row on rtA occupies the host cap without consuming the
	// member quota — the shared-runtime shape M-887 fixed counting for.
	var blocker pgtype.UUID
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, 'running', 0, 1, 1)
		RETURNING id`,
		f.agent.ID, util.MustParseUUID(f.rtA)).Scan(&blocker); err != nil {
		t.Fatalf("insert blocker: %v", err)
	}
	t.Cleanup(func() { _, _ = f.q.CancelAgentTask(context.Background(), blocker) })
	return f
}

func insertStampedQueued(t *testing.T, f *tierFailoverFixture, tierID, memberID, rtID string, age time.Duration) pgtype.UUID {
	t.Helper()
	ctx := context.Background()
	var id pgtype.UUID
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue
			(agent_id, runtime_id, tier_id, tier_member_id, status, priority, attempt, max_attempts, context)
		VALUES ($1, $2, $3, $4, 'queued', 0, 1, 1, '{}'::jsonb)
		RETURNING id`,
		f.agent.ID, util.MustParseUUID(rtID), util.MustParseUUID(tierID), util.MustParseUUID(memberID)).Scan(&id); err != nil {
		t.Fatalf("insert queued task: %v", err)
	}
	if age > 0 {
		if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET created_at = now() - ($2 * interval '1 second') WHERE id = $1`,
			id, age.Seconds()); err != nil {
			t.Fatalf("backdate task: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id) })
	return id
}

// TestRestampStaleStampedTierTask_MovesToFreeTier pins the M-897 fix: a task
// queued on a full runtime (rtA at host cap) moves to the tier with free
// slots on another runtime (rtB) once it waited past the bounded window.
func TestRestampStaleStampedTierTask_MovesToFreeTier(t *testing.T) {
	ctx := context.Background()
	cap1 := int32(1)
	f := staleMoveFixture(t, &cap1)

	var memberA, memberB pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierB)).Scan(&memberB); err != nil {
		t.Fatalf("load member B: %v", err)
	}

	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)
	freshID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 0)

	moved := f.svc.RestampStaleStampedTierTasks(ctx)
	if len(moved) != 1 {
		t.Fatalf("sweep moved %d rows, want 1", len(moved))
	}
	if got := util.UUIDToString(moved[0].ID); got != util.UUIDToString(staleID) {
		t.Fatalf("moved task = %s, want stale %s", got, util.UUIDToString(staleID))
	}
	if got := util.UUIDToString(moved[0].RuntimeID); got != f.rtB {
		t.Errorf("moved runtime = %s, want %s", got, f.rtB)
	}
	if got := util.UUIDToString(moved[0].TierID); got != f.tierB {
		t.Errorf("moved tier = %s, want %s", got, f.tierB)
	}
	if got := util.UUIDToString(moved[0].TierMemberID); got != util.UUIDToString(memberB) {
		t.Errorf("moved member = %s, want %s", got, util.UUIDToString(memberB))
	}

	// The fresh row on the same full stamp stays queued where it is.
	var freshRT, freshStatus string
	if err := f.pool.QueryRow(ctx, `SELECT runtime_id::text, status FROM agent_task_queue WHERE id = $1`,
		freshID).Scan(&freshRT, &freshStatus); err != nil {
		t.Fatalf("read fresh task: %v", err)
	}
	if freshStatus != "queued" {
		t.Errorf("fresh task status = %s, want queued", freshStatus)
	}
	if freshRT != f.rtA {
		t.Errorf("fresh task runtime = %s, want %s (stays)", freshRT, f.rtA)
	}
}

// TestRestampStaleStampedTierTask_StampWithCapacityStays pins the no-churn
// half: an old row whose stamp still has a free slot never moves, even
// though another tier is also free.
func TestRestampStaleStampedTierTask_StampWithCapacityStays(t *testing.T) {
	ctx := context.Background()
	f := staleMoveFixture(t, nil) // no host cap on rtA: the stamp has capacity

	var memberA pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)

	if moved := f.svc.RestampStaleStampedTierTasks(ctx); len(moved) != 0 {
		t.Fatalf("sweep moved %d rows, want 0 (stamp has capacity)", len(moved))
	}
	var rt, status string
	if err := f.pool.QueryRow(ctx, `SELECT runtime_id::text, status FROM agent_task_queue WHERE id = $1`,
		staleID).Scan(&rt, &status); err != nil {
		t.Fatalf("read task: %v", err)
	}
	if status != "queued" || rt != f.rtA {
		t.Errorf("task = (%s, %s), want (queued, %s)", status, rt, f.rtA)
	}
}

// TestRestampStaleStampedTierTask_CooledStampMoves pins the M-897 review gap:
// a stale row stamped on a cooled member must NOT count as capacity even when
// the runtime has free slots. Without the health guards in
// staleStampHasCapacity the row stays stuck behind a cooldown that only a
// task finish would clear.
func TestRestampStaleStampedTierTask_CooledStampMoves(t *testing.T) {
	ctx := context.Background()
	f := staleMoveFixture(t, nil) // rtA uncapped: free slots everywhere

	var memberA, memberB pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierB)).Scan(&memberB); err != nil {
		t.Fatalf("load member B: %v", err)
	}
	// Cool member A: the stamp is unhealthy, so it is not capacity even
	// though rtA has free slots.
	if err := f.q.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
		ID:            memberA,
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(30 * time.Minute), Valid: true},
	}); err != nil {
		t.Fatalf("cool member A: %v", err)
	}

	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)

	moved := f.svc.RestampStaleStampedTierTasks(ctx)
	if len(moved) != 1 {
		t.Fatalf("sweep moved %d rows, want 1 (cooled stamp is not capacity)", len(moved))
	}
	if got := util.UUIDToString(moved[0].ID); got != util.UUIDToString(staleID) {
		t.Fatalf("moved task = %s, want stale %s", got, util.UUIDToString(staleID))
	}
	if got := util.UUIDToString(moved[0].TierID); got != f.tierB {
		t.Errorf("moved tier = %s, want %s", got, f.tierB)
	}
}

// TestRestampStaleStampedTierTask_DisabledStampMoves pins the second half of
// the M-897 review gap: a disabled member is not capacity either.
func TestRestampStaleStampedTierTask_DisabledStampMoves(t *testing.T) {
	ctx := context.Background()
	f := staleMoveFixture(t, nil) // rtA uncapped: free slots everywhere

	var memberA pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE model_tier_member SET enabled = false WHERE id = $1`, memberA); err != nil {
		t.Fatalf("disable member A: %v", err)
	}

	staleID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 11*time.Minute)

	moved := f.svc.RestampStaleStampedTierTasks(ctx)
	if len(moved) != 1 {
		t.Fatalf("sweep moved %d rows, want 1 (disabled stamp is not capacity)", len(moved))
	}
	if got := util.UUIDToString(moved[0].ID); got != util.UUIDToString(staleID) {
		t.Fatalf("moved task = %s, want stale %s", got, util.UUIDToString(staleID))
	}
	// The task must leave the dead member stamp. The resolver drops it onto
	// the tier's legacy memberless path (same tier, no member) when that has
	// capacity, or onto the next free tier — either way it is claimable.
	if got := util.UUIDToString(moved[0].TierMemberID); got == util.UUIDToString(memberA) {
		t.Errorf("moved member = %s, want off the disabled member %s", got, util.UUIDToString(memberA))
	}
}

// M-1009: a lone queued row on an idle provider_slots=1 member must read as
// "stamp has capacity". The committed count includes queued rows, so without
// self-exclusion the row counted against itself and the sweep falsely moved
// (or churned) it. A genuinely running row still fills the slot.
func TestStaleStampHasCapacity_ExcludesSelfMember(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	member := seedTierMember(t, f.q, f.tierA, f.rtA, "opencode", "model-a", 0, 1)
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier_member WHERE id = $1`, member.ID)
	})
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
		util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("ready runtime A: %v", err)
	}

	queuedID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(member.ID), f.rtA, 0)
	task := db.AgentTaskQueue{
		ID:           queuedID,
		AgentID:      f.agent.ID,
		RuntimeID:    util.MustParseUUID(f.rtA),
		TierID:       member.TierID,
		TierMemberID: member.ID,
	}
	if !f.svc.staleStampHasCapacity(ctx, f.agent, task) {
		t.Fatal("single queued row on idle provider_slots=1 member must have capacity (self excluded)")
	}

	// A running row on the member really does fill the only slot.
	var runningID pgtype.UUID
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, $3, $4, 'running', 0, 1, 1)
		RETURNING id`,
		f.agent.ID, util.MustParseUUID(f.rtA), member.TierID, member.ID).Scan(&runningID); err != nil {
		t.Fatalf("insert running task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, runningID)
	})
	if f.svc.staleStampHasCapacity(ctx, f.agent, task) {
		t.Fatal("stamp with its one slot running must report no capacity")
	}
}

// M-1009: the legacy (memberless) stamp path gets the same self-exclusion.
func TestStaleStampHasCapacity_ExcludesSelfLegacy(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE model_tier SET provider_slots = 1 WHERE id = $1`, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("set tier slots: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
		util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("ready runtime A: %v", err)
	}

	insertLegacy := func(status string) pgtype.UUID {
		t.Helper()
		var id pgtype.UUID
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, status, priority, attempt, max_attempts)
			VALUES ($1, $2, $3, $4, 0, 1, 1)
			RETURNING id`,
			f.agent.ID, util.MustParseUUID(f.rtA), util.MustParseUUID(f.tierA), status).Scan(&id); err != nil {
			t.Fatalf("insert legacy %s task: %v", status, err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id)
		})
		return id
	}

	queuedID := insertLegacy("queued")
	task := db.AgentTaskQueue{
		ID:        queuedID,
		AgentID:   f.agent.ID,
		RuntimeID: util.MustParseUUID(f.rtA),
		TierID:    util.MustParseUUID(f.tierA),
	}
	if !f.svc.staleStampHasCapacity(ctx, f.agent, task) {
		t.Fatal("single queued row on idle provider_slots=1 legacy tier must have capacity (self excluded)")
	}

	insertLegacy("running")
	if f.svc.staleStampHasCapacity(ctx, f.agent, task) {
		t.Fatal("legacy stamp with its one slot running must report no capacity")
	}
}

// M-1009: a warm row whose cache window expired is sweep-eligible at once,
// however young it is; a plain young row is not listed yet. The list is
// global (shared test DB), so assertions are on this fixture's own row IDs.
func TestListStaleStampedTierTasks_IncludesExpiredWarmRow(t *testing.T) {
	ctx := context.Background()
	f := staleMoveFixture(t, nil)

	var memberA pgtype.UUID
	if err := f.pool.QueryRow(ctx, `SELECT id FROM model_tier_member WHERE tier_id = $1`,
		util.MustParseUUID(f.tierA)).Scan(&memberA); err != nil {
		t.Fatalf("load member A: %v", err)
	}

	warmExpiredID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 0)
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_task_queue SET is_warm_resume = true, warm_wait_until = now() - interval '1 minute' WHERE id = $1`,
		warmExpiredID); err != nil {
		t.Fatalf("expire warm window: %v", err)
	}
	freshID := insertStampedQueued(t, f, f.tierA, util.UUIDToString(memberA), f.rtA, 0)

	// Cutoff inside the park window: both rows are younger than it, so only
	// the expired warm row qualifies (via the warm_wait_until branch).
	rows, err := f.q.ListStaleStampedTierTasks(ctx, db.ListStaleStampedTierTasksParams{
		OlderThan: pgtype.Timestamptz{Time: time.Now().Add(-5 * time.Minute), Valid: true},
		LimitN:    500,
	})
	if err != nil {
		t.Fatalf("list stale stamped: %v", err)
	}
	foundWarm, foundFresh := false, false
	for _, row := range rows {
		if row.ID == warmExpiredID {
			foundWarm = true
		}
		if row.ID == freshID {
			foundFresh = true
		}
	}
	if !foundWarm {
		t.Error("young warm row with expired warm_wait_until must be sweep-eligible")
	}
	if foundFresh {
		t.Error("young non-warm row must not be sweep-eligible yet")
	}
}
