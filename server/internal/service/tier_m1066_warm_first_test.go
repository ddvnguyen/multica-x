package service

// M-1066: one warm-session-first resolver for issue turns. These DB-backed
// tests cover the acceptance matrix: below-floor and unrated warm reuse,
// non-auto-pick bound tiers with the manual-only owner gate, a busy warm
// member that waits while a cooling one spills, non-clobbering bindings,
// and lease-aware fallback ordering.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A warm session is not a fresh pick: an urgent issue raises the quality
// floor, yet the below-floor warm tier keeps the turn.
func TestM1066_BelowFloorWarmReuse(t *testing.T) {
	for _, tc := range []struct {
		name    string
		quality any
	}{
		{name: "below floor", quality: i32(52)},
		{name: "unrated", quality: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWarm935Setup(t)
			ctx := context.Background()
			var q pgtype.Int4
			if v, ok := tc.quality.(*int32); ok && v != nil {
				q = pgtype.Int4{Int32: *v, Valid: true}
			}
			if _, err := w.s.pool.Exec(ctx,
				`UPDATE model_tier SET quality = $1 WHERE id = $2`, q, w.warmTier.ID); err != nil {
				t.Fatalf("set warm quality: %v", err)
			}
			w.seedWarmSession(t, "sess-m1066-floor-"+tc.name, nil)
			urgent := w.s.fx.Issue(t, "m1066 floor "+tc.name, testutil.Cols{"priority": "urgent"})
			if _, err := w.s.pool.Exec(ctx,
				`UPDATE agent_task_queue SET issue_id = $1 WHERE issue_id = $2`,
				util.MustParseUUID(urgent), util.MustParseUUID(w.issue)); err != nil {
				t.Fatalf("move warm session: %v", err)
			}
			res, err := w.s.svc.resolveAgentTierForIssueWithOverride(ctx,
				w.eng, util.MustParseUUID(urgent), nil, TierTriggerOverride{})
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			wantTier935(t, w, res, w.warmTier, w.warmMember, "below-floor warm reuse")
			if !res.isWarmResume || !res.warmWaitUntil.Valid {
				t.Fatalf("warm reuse must carry resume marks: %+v", res)
			}
		})
	}
}

// A bound tier excluded from the fresh list by model_tier_role.auto_pick=false
// is still reused while warm. Once it becomes manual-only, only an Owner
// trigger may spend it (M-798).
func TestM1066_NonAutoPickBoundWarmAndManualOnlyGuard(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier_role SET auto_pick = false WHERE tier_id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("clear auto_pick: %v", err)
	}
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	w.seedWarmSession(t, "sess-m1066-nonautopick", nil)

	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.warmTier, w.warmMember, "non-auto-pick bound warm reuse")
	if !res.isWarmResume {
		t.Fatal("non-auto-pick warm reuse must carry is_warm_resume")
	}

	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier SET manual_only = true WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("set manual_only: %v", err)
	}
	agentPick := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, agentPick, w.cheapTier, "manual-only warm tier not auto-reused")
	owner := util.MustParseUUID(w.s.fx.UserID)
	ownerPick := w.resolve(t, TierTriggerOverride{Requester: owner})
	m958WantTier(t, ownerPick, w.warmTier, "owner may reuse manual-only warm tier")
}

// A busy warm member pins the turn with a cache deadline; a cooling warm
// member is unhealthy and spills to the cold ladder.
func TestM1066_BusyWarmWaitsCoolingSpills(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	w.seedWarmSession(t, "sess-m1066-busy", nil)
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier_member SET provider_slots = 1 WHERE id = $1`, w.warmMember.ID); err != nil {
		t.Fatalf("shrink warm member: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status":         "running",
	})
	busy := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, busy, w.warmTier, w.warmMember, "busy warm member waits")
	if !busy.isWarmResume || !busy.warmWaitUntil.Valid || !busy.warmWaitUntil.Time.After(time.Now().Add(30*time.Second)) {
		t.Fatalf("busy warm member must pin past the 30s threshold: %+v", busy)
	}

	if err := w.s.qq.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
		ID:            w.warmMember.ID,
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
	}); err != nil {
		t.Fatalf("cool warm member: %v", err)
	}
	spill := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, spill, w.cheapTier, w.cheapMember, "cooling warm member spills cold")
}

// A transient auto spill must not overwrite a healthy binding; a first bind,
// an explicit pick and a failover replacement may write one.
func TestM1066_StampTierBindingNonClobbering(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	bound := db.GetIssueRoleTierBindingParams{IssueID: util.MustParseUUID(w.issue), AgentID: w.eng.ID}
	stamp := func(member db.ModelTierMember, tier db.ModelTier, explicit bool, skip bool) {
		t.Helper()
		w.s.svc.stampTierBinding(ctx, db.AgentTaskQueue{
			IssueID: util.MustParseUUID(w.issue), AgentID: w.eng.ID,
			TierID: tier.ID, TierMemberID: member.ID, TierExplicit: explicit,
		}, TierTriggerOverride{SkipWarmAffinity: skip})
	}
	wantBound := func(tier db.ModelTier, boundBy string, what string) {
		t.Helper()
		got, err := w.s.qq.GetIssueRoleTierBinding(ctx, bound)
		if err != nil {
			t.Fatalf("%s: reload binding: %v", what, err)
		}
		if util.UUIDToString(got.TierID) != util.UUIDToString(tier.ID) || got.BoundBy != boundBy {
			t.Fatalf("%s: binding = %s/%s, want %s/%s", what,
				util.UUIDToString(got.TierID), got.BoundBy, tier.Name, boundBy)
		}
	}

	// First auto bind.
	stamp(w.warmMember, w.warmTier, false, false)
	wantBound(w.warmTier, "auto", "first bind")

	// A transient spill onto the cheap tier preserves the warm binding.
	stamp(w.cheapMember, w.cheapTier, false, false)
	wantBound(w.warmTier, "auto", "transient spill")

	// A failover replacement does rebind.
	stamp(w.cheapMember, w.cheapTier, false, true)
	wantBound(w.cheapTier, "auto", "failover replacement")

	// An explicit pick always rebinds and is never clobbered by auto.
	stamp(w.warmMember, w.warmTier, true, false)
	wantBound(w.warmTier, "explicit", "explicit pick")
	stamp(w.cheapMember, w.cheapTier, false, false)
	wantBound(w.warmTier, "explicit", "auto after explicit")
}

// With no qualifying tier, a tier holding an open sunk hour_quota lease wins
// fallback over unrated tiers with a lower role idx.
func TestM1066_FallbackPrefersOpenHourLease(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier SET quality = NULL WHERE id IN ($1, $2)`, w.cheapTier.ID, w.warmTier.ID); err != nil {
		t.Fatalf("clear quality: %v", err)
	}
	leased := m1015HourQuotaTier(t, util.UUIDToString(w.warmTier.ID))
	now := time.Now()
	lease, err := w.s.qq.CreateTierSessionLease(ctx, db.CreateTierSessionLeaseParams{
		WorkspaceID:   util.MustParseUUID(w.s.wsID),
		TierID:        leased.ID,
		TierMemberID:  w.warmMember.ID,
		RuntimeID:     w.rtWarm,
		Model:         w.warmMember.Model,
		StartedAt:     pgtype.Timestamptz{Time: now, Valid: true},
		ExpiresAt:     pgtype.Timestamptz{Time: now.Add(40 * time.Minute), Valid: true},
		CreditCostUsd: m1015Numeric(t, "1.5"),
	})
	if err != nil {
		t.Fatalf("open lease: %v", err)
	}
	t.Cleanup(func() {
		_, _ = w.s.pool.Exec(context.Background(), `DELETE FROM tier_session_lease WHERE id = $1`, lease.ID)
	})

	cheap, err := w.s.qq.GetModelTierByID(ctx, w.cheapTier.ID)
	if err != nil {
		t.Fatalf("reload cheap tier: %v", err)
	}
	tiers := []db.ModelTier{cheap, leased}
	membersByTier, runtimes := w.s.svc.batchTierMembersAndRuntimes(ctx, tiers)
	costOf := w.s.svc.effectiveCostOf(ctx, membersByTier)
	if got := costOf(leased); got != 0 {
		t.Fatalf("open lease effective cost = %v, want 0", got)
	}
	idxOf := func(t db.ModelTier) int32 {
		if util.UUIDToString(t.ID) == util.UUIDToString(cheap.ID) {
			return 0
		}
		return 1
	}
	av, ok := fallbackTierMember(ctx, w.s.qq, tiers, membersByTier, runtimes, 70, now, idxOf, costOf)
	if !ok {
		t.Fatal("fallback found no member")
	}
	if util.UUIDToString(av.tier.ID) != util.UUIDToString(leased.ID) {
		t.Fatalf("fallback tier = %s, want leased tier (idx 1) over cheaper idx 0",
			util.UUIDToString(av.tier.ID))
	}
}

// A failover replacement still bypasses warmth entirely.
func TestM1066_SkipWarmAffinityBypassesWarm(t *testing.T) {
	w := newWarm935Setup(t)
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	w.seedWarmSession(t, "sess-m1066-skip", nil)
	res := w.resolve(t, TierTriggerOverride{SkipWarmAffinity: true})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "failover bypasses warm")
}
