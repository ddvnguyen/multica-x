package service

// M-1331: unit and DB-backed tests for the Freebuff single-slot hour_quota
// collision guard and 1-hour warm-window batch packing / cold-start guard.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func m1331Tier(idStr, name, costModel, costCfg string) db.ModelTier {
	var id pgtype.UUID
	_ = id.Scan(idStr)
	return db.ModelTier{
		ID:            id,
		Name:          name,
		CostModel:     costModel,
		CostConfig:    []byte(costCfg),
		ProviderSlots: 1,
		CreatedAt:     pgtype.Timestamptz{Time: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true},
	}
}

func TestM1331HourQuotaRuntimeCap(t *testing.T) {
	int4 := func(v int32) pgtype.Int4 { return pgtype.Int4{Int32: v, Valid: true} }

	// Single-slot hour_quota tightens NULL and >1 runtime caps to 1.
	if got := hourQuotaRuntimeCap(CostModelHourQuota, 1, pgtype.Int4{}); !got.Valid || got.Int32 != 1 {
		t.Fatalf("hour_quota slots=1 NULL cap = %+v, want 1", got)
	}
	if got := hourQuotaRuntimeCap(CostModelHourQuota, 1, int4(5)); !got.Valid || got.Int32 != 1 {
		t.Fatalf("hour_quota slots=1 cap=5 = %+v, want 1", got)
	}
	if got := hourQuotaRuntimeCap(CostModelHourQuota, 0, pgtype.Int4{}); !got.Valid || got.Int32 != 1 {
		t.Fatalf("hour_quota slots=0 NULL cap = %+v, want 1", got)
	}
	// Stricter explicit cap (0) stays untouched.
	if got := hourQuotaRuntimeCap(CostModelHourQuota, 1, int4(0)); !got.Valid || got.Int32 != 0 {
		t.Fatalf("hour_quota slots=1 cap=0 = %+v, want 0", got)
	}
	// Multi-slot hour_quota and token_quota/local_power pass through unchanged.
	if got := hourQuotaRuntimeCap(CostModelHourQuota, 2, int4(5)); !got.Valid || got.Int32 != 5 {
		t.Fatalf("hour_quota slots=2 cap=5 = %+v, want 5", got)
	}
	if got := hourQuotaRuntimeCap(CostModelTokenQuota, 1, pgtype.Int4{}); got.Valid {
		t.Fatalf("token_quota slots=1 NULL cap = %+v, want NULL", got)
	}
}

func TestM1331SingleSlotCollisionGuardBlocksSecondTierOnSameRuntime(t *testing.T) {
	// Freebuff runtime 0ca44a4e with MaxConcurrentTasks unset (NULL).
	rt := db.AgentRuntime{Status: "online", MaxConcurrentTasks: pgtype.Int4{}}
	adj := hourQuotaAdjustedRuntime(CostModelHourQuota, 1, rt)
	if !adj.MaxConcurrentTasks.Valid || adj.MaxConcurrentTasks.Int32 != 1 {
		t.Fatalf("adjusted runtime cap = %+v, want 1", adj.MaxConcurrentTasks)
	}

	// Tier B (deepseek-efficient[freebuff]) has 0 of its own runs, while
	// Tier A (solar-mini[freebuff]) already occupies the shared runtime (1).
	if free := TierMemberFreeSlots(1, 0, 0, 1, adj.MaxConcurrentTasks); free > 0 {
		t.Fatalf("free = %d, want <= 0 when another tier occupies shared 1-slot hour_quota runtime", free)
	}
	// Even with a warm-resume burst requested, the 1-slot runtime cap blocks it.
	if free := TierMemberFreeSlots(1, 2, 0, 1, adj.MaxConcurrentTasks); free > 0 {
		t.Fatalf("warm burst free = %d, want <= 0 on occupied 1-slot hour_quota runtime", free)
	}
	// When the shared runtime is idle (0), the single slot is free.
	if free := TierMemberFreeSlots(1, 0, 0, 0, adj.MaxConcurrentTasks); free != 1 {
		t.Fatalf("idle free = %d, want 1", free)
	}
}

func TestM1331BlockHourQuotaColdStart(t *testing.T) {
	paidCfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":1.5}`)
	freeCfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":0}`)
	emptyCfg := []byte(`{}`)
	warm := &LeaseStats{Active: true, RemainingSec: 45 * 60, WindowMinutes: 60}

	// Cold PAID hour_quota must NOT start for low/medium/trivial (difficulty < 3).
	for _, diff := range []int{1, 2} {
		if !BlockHourQuotaColdStart(CostModelHourQuota, paidCfg, nil, diff) {
			t.Errorf("cold paid hour_quota difficulty=%d should be blocked", diff)
		}
		// Active warm window is NOT a cold start, so it must NOT be blocked.
		if BlockHourQuotaColdStart(CostModelHourQuota, paidCfg, warm, diff) {
			t.Errorf("warm paid hour_quota difficulty=%d should not be blocked as cold start", diff)
		}
		// Free hour_quota tiers (e.g. solar-mini, beam) must NEVER be blocked.
		if BlockHourQuotaColdStart(CostModelHourQuota, freeCfg, nil, diff) {
			t.Errorf("free hour_quota (credit=0) difficulty=%d should not be blocked", diff)
		}
		if BlockHourQuotaColdStart(CostModelHourQuota, emptyCfg, nil, diff) {
			t.Errorf("unpriced free hour_quota (empty cfg) difficulty=%d should not be blocked", diff)
		}
	}
	// Hard/important work (difficulty >= 3: high=4, urgent=5, complexity>=5->3) may open a paid window.
	for _, diff := range []int{3, 4, 5} {
		if BlockHourQuotaColdStart(CostModelHourQuota, paidCfg, nil, diff) {
			t.Errorf("cold paid hour_quota difficulty=%d should be allowed", diff)
		}
	}
	// Non-hour_quota regimes are never blocked.
	if BlockHourQuotaColdStart(CostModelTokenQuota, nil, nil, 1) {
		t.Error("token_quota must never be blocked by cold-start guard")
	}
}

func TestM1331ShouldPackHourQuotaWarmWindow(t *testing.T) {
	paidCfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":1.5}`)
	freeCfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":0}`)
	cases := []struct {
		name       string
		costModel  string
		costCfg    []byte
		lease      *LeaseStats
		difficulty int
		want       bool
	}{
		{
			name:      "active paid >10m remaining with high difficulty packs",
			costModel: CostModelHourQuota, costCfg: paidCfg,
			lease: &LeaseStats{Active: true, RemainingSec: 10*60 + 1, WindowMinutes: 60}, difficulty: 4, want: true,
		},
		{
			name:      "exact 10m remaining does not pack (strict >10m)",
			costModel: CostModelHourQuota, costCfg: paidCfg,
			lease: &LeaseStats{Active: true, RemainingSec: 10 * 60, WindowMinutes: 60}, difficulty: 4, want: false,
		},
		{
			name:      "free hour_quota does not trigger paid warm-window packing",
			costModel: CostModelHourQuota, costCfg: freeCfg,
			lease: &LeaseStats{Active: true, RemainingSec: 40 * 60, WindowMinutes: 60}, difficulty: 4, want: false,
		},
		{
			name:      "low/medium difficulty does not pack",
			costModel: CostModelHourQuota, costCfg: paidCfg,
			lease: &LeaseStats{Active: true, RemainingSec: 40 * 60, WindowMinutes: 60}, difficulty: 2, want: false,
		},
		{
			name:      "cold lease does not pack",
			costModel: CostModelHourQuota, costCfg: paidCfg,
			lease: nil, difficulty: 5, want: false,
		},
		{
			name:      "custom higher min_remaining_minutes respected",
			costModel: CostModelHourQuota, costCfg: []byte(`{"credit_cost_usd":1.5,"min_remaining_minutes":20}`),
			lease: &LeaseStats{Active: true, RemainingSec: 15 * 60, WindowMinutes: 60}, difficulty: 4, want: false,
		},
		{
			name:      "token_quota never packs",
			costModel: CostModelTokenQuota, costCfg: nil,
			lease: &LeaseStats{Active: true, RemainingSec: 40 * 60}, difficulty: 5, want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldPackHourQuotaWarmWindow(tc.costModel, tc.costCfg, tc.lease, tc.difficulty); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestM1331FilterAndPrioritizeHourQuota(t *testing.T) {
	freeTier := m1331Tier("00000000-0000-0000-0000-000000000001", "deepseek-flash-free", CostModelTokenQuota, "")
	biliTier := m1331Tier("00000000-0000-0000-0000-000000000002", "hilium-m[bili]", CostModelTokenQuota, "")
	fbFree := m1331Tier("00000000-0000-0000-0000-000000000005", "solar-mini[freebuff]", CostModelHourQuota, `{"credit_cost_usd":0}`)
	fbWarm := m1331Tier("00000000-0000-0000-0000-000000000003", "deepseek-efficient[freebuff]", CostModelHourQuota, `{"credit_cost_usd":1}`)
	fbCold := m1331Tier("00000000-0000-0000-0000-000000000004", "deepseek-flash[freebuff]", CostModelHourQuota, `{"credit_cost_usd":2}`)

	leases := map[string]*LeaseStats{
		util.UUIDToString(fbWarm.ID): {Active: true, RemainingSec: 35 * 60, WindowMinutes: 60},
		util.UUIDToString(fbCold.ID): nil,
		util.UUIDToString(fbFree.ID): nil,
	}
	leaseOf := func(tr db.ModelTier) *LeaseStats { return leases[util.UUIDToString(tr.ID)] }

	// Routine task (difficulty=2): cold PAID hour_quota is filtered out; free
	// hour_quota (solar-mini) and overflow tiers (deepseek-flash-free) remain.
	filtered := filterColdHourQuotaForDifficulty([]db.ModelTier{fbCold, fbFree, freeTier, biliTier}, leaseOf, 2)
	if len(filtered) != 3 || filtered[0].Name != "solar-mini[freebuff]" || filtered[1].Name != "deepseek-flash-free" || filtered[2].Name != "hilium-m[bili]" {
		t.Fatalf("routine filter = %+v, want [solar-mini[freebuff], deepseek-flash-free, hilium-m[bili]]", filtered)
	}

	// Starvation guard: if EVERY eligible tier is cold paid hour_quota, keep them
	// so the role does not park into tier_exhausted.
	onlyPaid := filterColdHourQuotaForDifficulty([]db.ModelTier{fbCold}, leaseOf, 2)
	if len(onlyPaid) != 1 || onlyPaid[0].Name != "deepseek-flash[freebuff]" {
		t.Fatalf("all-paid starvation guard = %+v, want [deepseek-flash[freebuff]]", onlyPaid)
	}

	// Hard task (difficulty=4) with active warm window (>10m): warm paid hour_quota moves to front.
	ordered := prioritizePackableHourQuota([]db.ModelTier{freeTier, biliTier, fbWarm, fbCold}, leaseOf, 4)
	if ordered[0].Name != "deepseek-efficient[freebuff]" {
		t.Fatalf("hard warm pack first = %q, want deepseek-efficient[freebuff]", ordered[0].Name)
	}
	if ordered[1].Name != "deepseek-flash-free" || ordered[2].Name != "hilium-m[bili]" || ordered[3].Name != "deepseek-flash[freebuff]" {
		t.Fatalf("unexpected stable order after packing: %v, %v, %v", ordered[1].Name, ordered[2].Name, ordered[3].Name)
	}
}

// TestM1331SingleSlotHourQuotaTwoTiersOneRuntimeDB verifies AC1 end-to-end
// against Postgres: two hour_quota tiers sharing one runtime with
// max_concurrent_tasks=NULL admit exactly one active run; the second run is
// requeued with tier_no_capacity at claim time, and the resolver overflows to
// a healthy alternative runtime instead of colliding.
func TestM1331SingleSlotHourQuotaTwoTiersOneRuntimeDB(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, agent, rtA, rtB, tierA, tierB := tierTestSetup(t, 1)
	svc := newTierTestService(pool, qq)

	// Shared runtime has no explicit host cap (NULL), matching Freebuff 0ca44a4e.
	if _, err := pool.Exec(ctx, `UPDATE agent_runtime SET max_concurrent_tasks = NULL WHERE id = $1`, util.MustParseUUID(rtA)); err != nil {
		t.Fatalf("clear runtime cap: %v", err)
	}
	// Mark both tiers as single-slot hour_quota.
	for _, tid := range []string{tierA, tierB} {
		if _, err := pool.Exec(ctx,
			`UPDATE model_tier SET cost_model = 'hour_quota', provider_slots = 1, cost_config = '{"session_window_minutes":60,"credit_cost_usd":1.0}'::jsonb WHERE id = $1`,
			util.MustParseUUID(tid),
		); err != nil {
			t.Fatalf("update tier %s: %v", tid, err)
		}
	}
	_ = qq.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(tierA))
	_ = qq.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(tierB))
	mA := seedTierMember(t, qq, tierA, rtA, "freebuff", "solar-mini", 0, 1)
	mBShared := seedTierMember(t, qq, tierB, rtA, "freebuff", "deepseek-efficient", 0, 1)

	// Task A occupies the shared 1-slot runtime via tierA/mA.
	var taskAID, taskBID pgtype.UUID
	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, $3, $4, 'running', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA), util.MustParseUUID(tierA), mA.ID,
	).Scan(&taskAID); err != nil {
		t.Fatalf("insert task A: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), taskAID) })

	// Task B targets tierB/mBShared on the SAME runtime rtA and arrives at claim.
	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, $3, $4, 'dispatched', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA), util.MustParseUUID(tierB), mBShared.ID,
	).Scan(&taskBID); err != nil {
		t.Fatalf("insert task B: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), taskBID) })

	taskB, err := qq.GetAgentTask(ctx, taskBID)
	if err != nil {
		t.Fatalf("load task B: %v", err)
	}
	requeued, outcome, err := enforceClaimTierCapacityInTx(ctx, qq, taskB)
	if err != nil {
		t.Fatalf("enforceClaimTierCapacityInTx: %v", err)
	}
	if !requeued || outcome != "tier_no_capacity" {
		t.Fatalf("got requeued=%v outcome=%q, want true/tier_no_capacity", requeued, outcome)
	}
	afterB, err := qq.GetAgentTask(ctx, taskBID)
	if err != nil {
		t.Fatalf("reload task B: %v", err)
	}
	if afterB.Status != "queued" {
		t.Fatalf("task B status = %q, want queued", afterB.Status)
	}

	// Add an overflow member on healthy runtime rtB; resolver must skip rtA
	// (occupied by task A) and pick rtB.
	_ = seedTierMember(t, qq, tierB, rtB, "opencode", "deepseek-flash-free", 1, 1)
	res, err := svc.resolveAgentTier(ctx, agent)
	if err != nil {
		t.Fatalf("resolve overflow: %v", err)
	}
	if got := util.UUIDToString(res.runtimeID); got != rtB {
		t.Fatalf("resolved runtime = %s, want overflow runtime %s", got, rtB)
	}
}

// TestM1331SingleSlotHourQuotaTieredUntieredCollisionDB verifies that the
// claim-time collision guard is keyed on the runtime itself:
//  1. tiered task running -> untiered claim on the same runtime requeues;
//  2. untiered task running -> tiered claim on the same runtime requeues;
//  3. disabling the binding allows an untiered claim to proceed.
func TestM1331SingleSlotHourQuotaTieredUntieredCollisionDB(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, agent, rtA, _, tierA, _ := tierTestSetup(t, 1)

	if _, err := pool.Exec(ctx, `UPDATE agent_runtime SET max_concurrent_tasks = NULL WHERE id = $1`, util.MustParseUUID(rtA)); err != nil {
		t.Fatalf("clear runtime cap: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE model_tier SET cost_model = 'hour_quota', provider_slots = 1, cost_config = '{"session_window_minutes":60,"credit_cost_usd":1.0}'::jsonb WHERE id = $1`,
		util.MustParseUUID(tierA),
	); err != nil {
		t.Fatalf("update tier %s: %v", tierA, err)
	}
	_ = qq.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(tierA))
	mA := seedTierMember(t, qq, tierA, rtA, "freebuff", "deepseek-efficient", 0, 1)

	// Subcase 1: tiered task running, untiered claim arrives -> must requeue.
	var tieredRunID, untieredClaimID pgtype.UUID
	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, $3, $4, 'running', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA), util.MustParseUUID(tierA), mA.ID,
	).Scan(&tieredRunID); err != nil {
		t.Fatalf("insert running tiered task: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), tieredRunID) })

	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, NULL, NULL, 'dispatched', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA),
	).Scan(&untieredClaimID); err != nil {
		t.Fatalf("insert untiered claim task: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), untieredClaimID) })

	untieredClaim, err := qq.GetAgentTask(ctx, untieredClaimID)
	if err != nil {
		t.Fatalf("load untiered claim: %v", err)
	}
	requeued, outcome, err := enforceClaimTierCapacityInTx(ctx, qq, untieredClaim)
	if err != nil {
		t.Fatalf("enforceClaimTierCapacityInTx (tiered->untiered): %v", err)
	}
	if !requeued || outcome != "tier_no_capacity" {
		t.Fatalf("tiered->untiered got requeued=%v outcome=%q, want true/tier_no_capacity", requeued, outcome)
	}
	if after, err := qq.GetAgentTask(ctx, untieredClaimID); err != nil {
		t.Fatalf("reload untiered claim: %v", err)
	} else if after.Status != "queued" {
		t.Fatalf("untiered claim status = %q, want queued", after.Status)
	}

	// Cancel running tiered task before reverse subcase.
	if _, err := qq.CancelAgentTask(ctx, tieredRunID); err != nil {
		t.Fatalf("cancel running tiered task: %v", err)
	}

	// Subcase 2: untiered task running, tiered claim arrives -> must requeue.
	var untieredRunID, tieredClaimID pgtype.UUID
	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, NULL, NULL, 'running', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA),
	).Scan(&untieredRunID); err != nil {
		t.Fatalf("insert running untiered task: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), untieredRunID) })

	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, $3, $4, 'dispatched', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA), util.MustParseUUID(tierA), mA.ID,
	).Scan(&tieredClaimID); err != nil {
		t.Fatalf("insert tiered claim task: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), tieredClaimID) })

	tieredClaim, err := qq.GetAgentTask(ctx, tieredClaimID)
	if err != nil {
		t.Fatalf("load tiered claim: %v", err)
	}
	requeued, outcome, err = enforceClaimTierCapacityInTx(ctx, qq, tieredClaim)
	if err != nil {
		t.Fatalf("enforceClaimTierCapacityInTx (untiered->tiered): %v", err)
	}
	if !requeued || outcome != "tier_no_capacity" {
		t.Fatalf("untiered->tiered got requeued=%v outcome=%q, want true/tier_no_capacity", requeued, outcome)
	}
	if after, err := qq.GetAgentTask(ctx, tieredClaimID); err != nil {
		t.Fatalf("reload tiered claim: %v", err)
	} else if after.Status != "queued" {
		t.Fatalf("tiered claim status = %q, want queued", after.Status)
	}

	// Subcase 3: disabling the 1-slot hour_quota member removes the runtime guard.
	if _, err := pool.Exec(ctx, `UPDATE model_tier_member SET enabled = FALSE WHERE id = $1`, mA.ID); err != nil {
		t.Fatalf("disable member: %v", err)
	}
	var secondUntieredID pgtype.UUID
	if err := pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, tier_member_id, status, priority, dispatched_at)
		 VALUES ($1, $2, NULL, NULL, 'dispatched', 1, now()) RETURNING id`,
		agent.ID, util.MustParseUUID(rtA),
	).Scan(&secondUntieredID); err != nil {
		t.Fatalf("insert second untiered task: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), secondUntieredID) })
	secondUntiered, err := qq.GetAgentTask(ctx, secondUntieredID)
	if err != nil {
		t.Fatalf("load second untiered task: %v", err)
	}
	requeued, outcome, err = enforceClaimTierCapacityInTx(ctx, qq, secondUntiered)
	if err != nil {
		t.Fatalf("enforceClaimTierCapacityInTx (disabled member): %v", err)
	}
	if requeued || outcome != "" {
		t.Fatalf("disabled member got requeued=%v outcome=%q, want false/\"\"", requeued, outcome)
	}
}
