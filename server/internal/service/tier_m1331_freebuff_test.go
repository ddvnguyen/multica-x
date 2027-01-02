package service

// M-1331: unit tests for the Freebuff single-slot hour_quota collision guard
// and 1-hour warm-window batch packing / cold-start guard.

import (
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
	cfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":1.5}`)
	warm := &LeaseStats{Active: true, RemainingSec: 45 * 60, WindowMinutes: 60}

	// Cold paid hour_quota must NOT start for low/medium/trivial (difficulty < 3).
	for _, diff := range []int{1, 2} {
		if !BlockHourQuotaColdStart(CostModelHourQuota, cfg, nil, diff) {
			t.Errorf("cold hour_quota difficulty=%d should be blocked", diff)
		}
		// Active warm window is NOT a cold start, so it must NOT be blocked.
		if BlockHourQuotaColdStart(CostModelHourQuota, cfg, warm, diff) {
			t.Errorf("warm hour_quota difficulty=%d should not be blocked as cold start", diff)
		}
	}
	// Hard/important work (difficulty >= 3: high=4, urgent=5, complexity>=5->3) may open a window.
	for _, diff := range []int{3, 4, 5} {
		if BlockHourQuotaColdStart(CostModelHourQuota, cfg, nil, diff) {
			t.Errorf("cold hour_quota difficulty=%d should be allowed", diff)
		}
	}
	// Non-hour_quota regimes are never blocked.
	if BlockHourQuotaColdStart(CostModelTokenQuota, nil, nil, 1) {
		t.Error("token_quota must never be blocked by cold-start guard")
	}
}

func TestM1331ShouldPackHourQuotaWarmWindow(t *testing.T) {
	cfg := []byte(`{"session_window_minutes":60,"credit_cost_usd":1.5}`)
	cases := []struct {
		name       string
		costModel  string
		costCfg    []byte
		lease      *LeaseStats
		difficulty int
		want       bool
	}{
		{
			name: "active >10m remaining with high difficulty packs",
			costModel: CostModelHourQuota, costCfg: cfg,
			lease: &LeaseStats{Active: true, RemainingSec: 10*60 + 1, WindowMinutes: 60}, difficulty: 4, want: true,
		},
		{
			name: "exact 10m remaining does not pack (strict >10m)",
			costModel: CostModelHourQuota, costCfg: cfg,
			lease: &LeaseStats{Active: true, RemainingSec: 10 * 60, WindowMinutes: 60}, difficulty: 4, want: false,
		},
		{
			name: "low/medium difficulty does not pack",
			costModel: CostModelHourQuota, costCfg: cfg,
			lease: &LeaseStats{Active: true, RemainingSec: 40 * 60, WindowMinutes: 60}, difficulty: 2, want: false,
		},
		{
			name: "cold lease does not pack",
			costModel: CostModelHourQuota, costCfg: cfg,
			lease: nil, difficulty: 5, want: false,
		},
		{
			name: "custom higher min_remaining_minutes respected",
			costModel: CostModelHourQuota, costCfg: []byte(`{"min_remaining_minutes":20}`),
			lease: &LeaseStats{Active: true, RemainingSec: 15 * 60, WindowMinutes: 60}, difficulty: 4, want: false,
		},
		{
			name: "token_quota never packs",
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
	fbWarm := m1331Tier("00000000-0000-0000-0000-000000000003", "deepseek-efficient[freebuff]", CostModelHourQuota, `{"credit_cost_usd":1}`)
	fbCold := m1331Tier("00000000-0000-0000-0000-000000000004", "deepseek-flash[freebuff]", CostModelHourQuota, `{"credit_cost_usd":2}`)

	leases := map[string]*LeaseStats{
		util.UUIDToString(fbWarm.ID): {Active: true, RemainingSec: 35 * 60, WindowMinutes: 60},
		util.UUIDToString(fbCold.ID): nil,
	}
	leaseOf := func(tr db.ModelTier) *LeaseStats { return leases[util.UUIDToString(tr.ID)] }

	// Routine task (difficulty=2): cold hour_quota is filtered out; overflows to healthy tiers.
	filtered := filterColdHourQuotaForDifficulty([]db.ModelTier{fbCold, freeTier, biliTier}, leaseOf, 2)
	if len(filtered) != 2 || filtered[0].Name != "deepseek-flash-free" || filtered[1].Name != "hilium-m[bili]" {
		t.Fatalf("routine filter = %+v, want [deepseek-flash-free, hilium-m[bili]]", filtered)
	}

	// Hard task (difficulty=4) with active warm window (>10m): warm hour_quota moves to front.
	ordered := prioritizePackableHourQuota([]db.ModelTier{freeTier, biliTier, fbWarm, fbCold}, leaseOf, 4)
	if ordered[0].Name != "deepseek-efficient[freebuff]" {
		t.Fatalf("hard warm pack first = %q, want deepseek-efficient[freebuff]", ordered[0].Name)
	}
	if ordered[1].Name != "deepseek-flash-free" || ordered[2].Name != "hilium-m[bili]" || ordered[3].Name != "deepseek-flash[freebuff]" {
		t.Fatalf("unexpected stable order after packing: %v, %v, %v", ordered[1].Name, ordered[2].Name, ordered[3].Name)
	}
}
