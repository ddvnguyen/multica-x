package service

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func tier1330(t *testing.T, quality *int32, isFree bool, cost *string, costModel string, quotaKinds ...string) db.ModelTier {
	t.Helper()
	tier := db.ModelTier{
		IsFree:     isFree,
		CostModel:  costModel,
		QuotaKinds: quotaKinds,
	}
	if quality != nil {
		tier.Quality = pgtype.Int4{Int32: *quality, Valid: true}
	}
	if cost != nil {
		var n pgtype.Numeric
		if err := n.Scan(*cost); err != nil {
			t.Fatalf("scan cost %q: %v", *cost, err)
		}
		tier.Cost = n
	}
	return tier
}

func TestTier1330_SuggestedMinDifficultyTable(t *testing.T) {
	zero := "0"
	five := "5"
	cases := []struct {
		name      string
		tier      db.ModelTier
		emp       TierEmpiricalQuality
		wantFloor int
	}{
		{"free low quality clamps to 1", tier1330(t, i32(30), true, nil, "token_quota"), TierEmpiricalQuality{}, 1},
		{"free mid quality clamps to 2", tier1330(t, i32(45), true, nil, "token_quota"), TierEmpiricalQuality{}, 2},
		{"free frontier quality clamps to 2", tier1330(t, i32(80), true, nil, "token_quota"), TierEmpiricalQuality{}, 2},
		{"local quota kind is band 3", tier1330(t, i32(60), false, &five, "token_quota", "local"), TierEmpiricalQuality{}, 2},
		{"local_power is band 3", tier1330(t, i32(70), false, &five, "local_power"), TierEmpiricalQuality{}, 2},
		{"zero cost is band 3", tier1330(t, i32(60), false, &zero, "token_quota"), TierEmpiricalQuality{}, 2},
		{"null cost is not free", tier1330(t, i32(40), false, nil, "token_quota"), TierEmpiricalQuality{}, 3},
		{"paid low clamps to 3", tier1330(t, i32(45), false, &five, "token_quota"), TierEmpiricalQuality{}, 3},
		{"paid standard 60 stays band 2 floor 3", tier1330(t, i32(60), false, &five, "token_quota"), TierEmpiricalQuality{}, 3},
		{"paid 62 maps to 4", tier1330(t, i32(62), false, &five, "token_quota"), TierEmpiricalQuality{}, 4},
		{"paid 70 frontier maps to 5", tier1330(t, i32(70), false, &five, "token_quota"), TierEmpiricalQuality{}, 5},
		{"unrated defaults to 45 (band 2 -> 3)", tier1330(t, nil, false, &five, "token_quota"), TierEmpiricalQuality{}, 3},
		{"empirical ignored below 5 runs", tier1330(t, i32(62), false, &five, "token_quota"), TierEmpiricalQuality{AvgModelAdjScore: 95, Runs: 4}, 4},
		{"empirical lift +10 promotes to frontier", tier1330(t, i32(62), false, &five, "token_quota"), TierEmpiricalQuality{AvgModelAdjScore: 80, Runs: 5}, 5},
		{"empirical lift -10 demotes", tier1330(t, i32(62), false, &five, "token_quota"), TierEmpiricalQuality{AvgModelAdjScore: 50, Runs: 5}, 3},
		{"empirical lift clamped to +10", tier1330(t, i32(62), false, &five, "token_quota"), TierEmpiricalQuality{AvgModelAdjScore: 200, Runs: 10}, 5},
	}
	for _, tc := range cases {
		if got := TierSuggestedMinDifficulty(tc.tier, tc.emp); got != tc.wantFloor {
			t.Errorf("%s: suggested = %d, want %d", tc.name, got, tc.wantFloor)
		}
	}
}

func TestTier1330_BlendedQualityClamp(t *testing.T) {
	tier := tier1330(t, i32(95), false, nil, "token_quota")
	if got, ok := TierEmpiricalDisplayQuality(tier, TierEmpiricalQuality{AvgModelAdjScore: 90, Runs: 5}); !ok || got != 100 {
		t.Fatalf("blended = %d ok=%v, want 100 true (quality clamps at 100)", got, ok)
	}
	if _, ok := TierEmpiricalDisplayQuality(tier, TierEmpiricalQuality{AvgModelAdjScore: 90, Runs: 4}); ok {
		t.Fatal("display empirical quality present below 5 runs, want absent")
	}
}

func TestTier1330_AutoAllFrontierResolvesOnRoutineTask(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1330 frontier rt")
	arch := s.agentWithRole(t, "m1330 arch", rt, "architect")
	frontier := s.tier(t, "m1330-frontier", 0, rt, []string{"architect"}, false, i32(75))
	s.selectTiers(t, arch, frontier)
	// Paid frontier tier: Band 1, quality 75 -> Auto floor 5.
	if _, err := s.pool.Exec(ctx, `UPDATE model_tier SET is_free = false, cost = 5 WHERE id = $1`, frontier.ID); err != nil {
		t.Fatalf("mark frontier paid: %v", err)
	}
	var minDiff int16
	if err := s.pool.QueryRow(ctx,
		`SELECT min_difficulty FROM model_tier_role WHERE tier_id = $1 AND role = 'architect'`, frontier.ID,
	).Scan(&minDiff); err != nil {
		t.Fatalf("read role min_difficulty: %v", err)
	}
	if minDiff != 0 {
		t.Fatalf("new role row min_difficulty = %d, want 0 (Auto)", minDiff)
	}

	routine := util.MustParseUUID(s.fx.Issue(t, "m1330 routine", testutil.Cols{"priority": "low"}))
	res, err := s.svc.resolveAgentTierForIssue(ctx, arch, routine, nil)
	if err != nil {
		t.Fatalf("routine resolve on all-frontier Auto list: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m1330-frontier" {
		t.Fatalf("resolved tier = %s, want m1330-frontier", got)
	}
	if res.qualityFallback {
		t.Fatal("Auto deferred pick stamped qualityFallback, want false (it meets the quality floor)")
	}
}

func TestTier1330_ExplicitFloorBeatsDeferredAuto(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1330 order rt")
	eng := s.agentWithRole(t, "m1330 order eng", rt, "engineer")
	autoTier := s.tier(t, "m1330-auto", 0, rt, []string{"engineer"}, false, i32(45))
	explicitTier := s.tier(t, "m1330-explicit", 1, rt, []string{"engineer"}, false, i32(50))
	s.selectTiers(t, eng, autoTier, explicitTier)
	setTierCost888(t, s, autoTier, "0")
	setTierCost888(t, s, explicitTier, "5")
	setRoleMinDifficulty888(t, s, explicitTier, "engineer", 1)

	// Auto tier quality 45 free -> floor 2, so difficulty 1 defers it even
	// though it is cheaper; the explicit min=1 tier is primary.
	routine := util.MustParseUUID(s.fx.Issue(t, "m1330 order issue", testutil.Cols{"priority": "low"}))
	res, err := s.svc.resolveAgentTierForIssue(ctx, eng, routine, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m1330-explicit" {
		t.Fatalf("resolved tier = %s, want m1330-explicit (primary before deferred Auto)", got)
	}
}

func TestTier1330_DeferredAutoFallsBackNotCapacityError(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1330 fallback rt")
	arch := s.agentWithRole(t, "m1330 fallback arch", rt, "architect")
	weak := s.tier(t, "m1330-weak", 0, rt, []string{"architect"}, false, i32(45))
	s.selectTiers(t, arch, weak)

	// quality 45 free -> Auto floor 2 > difficulty 1 (deferred); architect
	// required quality 55 > 45 so it cannot take the deferred-qualifying step,
	// but it must still resolve through the existing fallback, not capacity.
	routine := util.MustParseUUID(s.fx.Issue(t, "m1330 fallback issue", testutil.Cols{"priority": "low"}))
	res, err := s.svc.resolveAgentTierForIssue(ctx, arch, routine, nil)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m1330-weak" {
		t.Fatalf("resolved tier = %s, want m1330-weak", got)
	}
	if !res.qualityFallback {
		t.Fatal("below-floor fallback pick did not stamp qualityFallback")
	}
}

func TestTier1330_EmpiricalQualityLookup(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m1330 emp rt")
	arch := s.agentWithRole(t, "m1330 emp arch", rt, "architect")
	tier := s.tier(t, "m1330-emp", 0, rt, []string{"architect"}, false, i32(62))
	s.selectTiers(t, arch, tier)
	if _, err := s.pool.Exec(ctx, `UPDATE model_tier SET is_free = false, cost = 5 WHERE id = $1`, tier.ID); err != nil {
		t.Fatalf("mark tier paid: %v", err)
	}
	wsUUID := util.MustParseUUID(s.wsID)
	insertScore := func(adj int, infra bool, age time.Duration) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO mmx_run_score (task_id, workspace_id, tier_id, model_adj_score, infra_failure, created_at)
			VALUES (gen_random_uuid(), $1, $2, $3, $4, now() - $5::interval)`,
			wsUUID, tier.ID, adj, infra, age.String(),
		); err != nil {
			t.Fatalf("insert run score: %v", err)
		}
	}
	// Five recent scored runs at 80, plus excluded infra / old / null rows.
	for i := 0; i < 5; i++ {
		insertScore(80, false, 24*time.Hour)
	}
	insertScore(0, true, 24*time.Hour)
	insertScore(0, false, 60*24*time.Hour)

	emp := ListTierEmpiricalQualities(ctx, s.qq, wsUUID, time.Now())
	got, ok := emp[util.UUIDToString(tier.ID)]
	if !ok {
		t.Fatal("empirical rollup missing for tier")
	}
	if got.Runs != 5 || math.Abs(got.AvgModelAdjScore-80) > 0.001 {
		t.Fatalf("empirical = %+v, want 5 runs avg 80", got)
	}
	row, err := s.qq.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{ID: tier.ID, WorkspaceID: wsUUID})
	if err != nil {
		t.Fatalf("load tier: %v", err)
	}
	if storedSuggest := TierSuggestedMinDifficulty(row, TierEmpiricalQuality{}); storedSuggest != 4 {
		t.Fatalf("stored suggestion = %d, want 4", storedSuggest)
	}
	if empSuggest := TierSuggestedMinDifficulty(row, got); empSuggest != 5 {
		t.Fatalf("empirical suggestion = %d, want 5 (+10 lift promotes quality 62 to 72)", empSuggest)
	}
	if q, ok := TierEmpiricalDisplayQuality(row, got); !ok || q != 72 {
		t.Fatalf("display empirical quality = %d ok=%v, want 72 true", q, ok)
	}
}
