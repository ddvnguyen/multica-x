package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-888: quality x difficulty auto routing. These tests pin the five
// behaviour changes: priority-derived importance, the min_difficulty gate,
// the NULL-quality default, cost ordering, and thread stickiness re-checking
// the floor.

func setTierCost888(t *testing.T, s *tier423Setup, tier db.ModelTier, cost string) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(),
		`UPDATE model_tier SET cost = $2::numeric WHERE id = $1`, tier.ID, cost); err != nil {
		t.Fatalf("set tier cost %s: %v", tier.Name, err)
	}
}

func setRoleMinDifficulty888(t *testing.T, s *tier423Setup, tier db.ModelTier, role string, min int) {
	t.Helper()
	if err := s.qq.SetModelTierRoleMinDifficulty(context.Background(), db.SetModelTierRoleMinDifficultyParams{
		TierID: tier.ID, Role: role, MinDifficulty: int16(min),
	}); err != nil {
		t.Fatalf("set min_difficulty %s/%s: %v", tier.Name, role, err)
	}
}

// TestTier888_PriorityDefaultDifficulty pins the priority mapping and that an
// explicit stored important_level still wins over the priority default.
func TestTier888_PriorityDefaultDifficulty(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	wsUUID := util.MustParseUUID(s.wsID)

	cases := []struct {
		priority string
		want     int
	}{
		{"urgent", 5}, {"high", 4}, {"medium", 2}, {"low", 1}, {"none", 1}, {"", 1}, {"bogus", 1},
	}
	for _, tc := range cases {
		if got := tierDifficultyFromPriority(tc.priority); got != tc.want {
			t.Errorf("priority %q = %d, want %d", tc.priority, got, tc.want)
		}
	}

	highIssue := util.MustParseUUID(s.fx.Issue(t, "m888 high issue", testutil.Cols{"priority": "high"}))
	if got, _ := s.svc.difficultyFromIssue(ctx, wsUUID, highIssue, nil); got != 4 {
		t.Errorf("high priority difficulty = %d, want 4", got)
	}
	noneIssue := util.MustParseUUID(s.fx.Issue(t, "m888 none issue", testutil.Cols{}))
	if got, _ := s.svc.difficultyFromIssue(ctx, wsUUID, noneIssue, nil); got != 1 {
		t.Errorf("no priority difficulty = %d, want 1", got)
	}

	// An explicit important_level=1 survives the priority default.
	def, err := s.qq.CreateIssueProperty(ctx, db.CreateIssuePropertyParams{
		WorkspaceID: wsUUID, Name: "important_level", Type: "number", Config: []byte(`{}`),
	})
	if err != nil {
		t.Fatalf("create important_level def: %v", err)
	}
	bag, _ := json.Marshal(map[string]any{util.UUIDToString(def.ID): 1})
	if got, _ := s.svc.difficultyFromIssue(ctx, wsUUID, highIssue, bag); got != 1 {
		t.Errorf("explicit important_level 1 = %d, want 1 (priority must not override)", got)
	}
}

// TestTier888_MinDifficultyGate: a tier marked min_difficulty=5 only
// auto-picks the hardest tasks; routine work falls to the cheaper tier.
func TestTier888_MinDifficultyGate(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m888 gate rt")
	eng := s.agentWithRole(t, "m888 gate eng", rt, "engineer")
	cheap := s.tier(t, "m888-cheap", 0, rt, []string{"engineer"}, false, i32(50))
	strong := s.tier(t, "m888-strong", 1, rt, []string{"engineer"}, false, i32(70))
	s.selectTiers(t, eng, cheap, strong)
	setTierCost888(t, s, cheap, "1")
	setTierCost888(t, s, strong, "0")
	setRoleMinDifficulty888(t, s, strong, "engineer", 5)

	routine := util.MustParseUUID(s.fx.Issue(t, "m888 routine", testutil.Cols{"priority": "low"}))
	res, err := s.svc.resolveAgentTierForIssue(ctx, eng, routine, nil)
	if err != nil {
		t.Fatalf("routine resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m888-cheap" {
		t.Fatalf("routine resolve = %s, want m888-cheap (strong gated out)", got)
	}

	critical := util.MustParseUUID(s.fx.Issue(t, "m888 critical", testutil.Cols{"priority": "urgent"}))
	res, err = s.svc.resolveAgentTierForIssue(ctx, eng, critical, nil)
	if err != nil {
		t.Fatalf("critical resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m888-strong" {
		t.Fatalf("critical resolve = %s, want m888-strong (gate open, cheapest)", got)
	}
}

// TestTier888_CostThenIdx: qualifying tiers order by cost ASC then idx ASC;
// an unknown (NULL) cost sorts last rather than counting as free.
func TestTier888_CostThenIdx(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m888 cost rt")
	eng := s.agentWithRole(t, "m888 cost eng", rt, "engineer")
	pricey := s.tier(t, "m888-pricey", 0, rt, []string{"engineer"}, false, i32(60))
	cheap := s.tier(t, "m888-cheap2", 1, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, pricey, cheap)
	setTierCost888(t, s, pricey, "5")
	setTierCost888(t, s, cheap, "1")

	res := mustResolve423(t, s, eng)
	if got := tierName423(t, s, res.tierID); got != "m888-cheap2" {
		t.Fatalf("cost order = %s, want m888-cheap2 (cheaper despite higher idx)", got)
	}

	// Equal cost → idx order.
	setTierCost888(t, s, cheap, "5")
	res = mustResolve423(t, s, eng)
	if got := tierName423(t, s, res.tierID); got != "m888-pricey" {
		t.Fatalf("equal cost order = %s, want m888-pricey (idx tie-break)", got)
	}

	// Unknown cost is not free: the measured 5 still wins.
	if _, err := s.pool.Exec(ctx, `UPDATE model_tier SET cost = NULL WHERE id = $1`, pricey.ID); err != nil {
		t.Fatalf("clear cost: %v", err)
	}
	res = mustResolve423(t, s, eng)
	if got := tierName423(t, s, res.tierID); got != "m888-cheap2" {
		t.Fatalf("NULL cost order = %s, want m888-cheap2 (unknown sorts last)", got)
	}
}

// TestTier888_UnratedNotFreePass: an unrated tier can carry routine work
// (assumed 45) but must not win a hard task where the floor is above 45.
func TestTier888_UnratedNotFreePass(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m888 unrated rt")
	eng := s.agentWithRole(t, "m888 unrated eng", rt, "engineer")
	unrated := s.tier(t, "m888-unrated", 0, rt, []string{"engineer"}, false, nil)
	measured := s.tier(t, "m888-measured", 1, rt, []string{"engineer"}, false, i32(70))
	s.selectTiers(t, eng, unrated, measured)
	setTierCost888(t, s, unrated, "0")
	setTierCost888(t, s, measured, "1")

	hard := util.MustParseUUID(s.fx.Issue(t, "m888 hard unrated", testutil.Cols{"priority": "urgent"}))
	res, err := s.svc.resolveAgentTierForIssue(ctx, eng, hard, nil)
	if err != nil {
		t.Fatalf("hard resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m888-measured" {
		t.Fatalf("hard resolve = %s, want m888-measured (unrated must not win)", got)
	}
	if res.qualityUnverified {
		t.Fatal("hard resolve stamped unverified on a measured tier")
	}

	routine := util.MustParseUUID(s.fx.Issue(t, "m888 routine unrated", testutil.Cols{"priority": "low"}))
	res, err = s.svc.resolveAgentTierForIssue(ctx, eng, routine, nil)
	if err != nil {
		t.Fatalf("routine resolve: %v", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m888-unrated" {
		t.Fatalf("routine resolve = %s, want m888-unrated (cheap, floor admits 45)", got)
	}
	if !res.qualityUnverified {
		t.Fatal("routine resolve did not stamp the unrated tier unverified")
	}
}

// TestTier888_ThreadStickinessKeepsWarm: the fresh quality floor still
// escalates cold thread stickiness, but an open conversation on the weak tier
// is not a fresh pick and keeps its tier (M-1066, accepted tradeoff).
func TestTier888_ThreadStickinessKeepsWarm(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m888 sticky rt")
	weak := s.tier(t, "m888-sticky-weak", 0, rt, []string{"engineer"}, false, i32(50))
	strong := s.tier(t, "m888-sticky-strong", 1, rt, []string{"engineer"}, false, i32(70))
	role := roleForPilot(t, s, "m888 engineer role", "engineer")
	requester := util.MustParseUUID(s.fx.UserID)

	issueID := s.fx.Issue(t, "m888 sticky issue", testutil.Cols{"priority": "urgent"})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	reply := s.fx.Comment(t, issueID, "reply", testutil.Cols{"parent_id": root})
	// The thread's earlier run used the weak tier.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": root,
		"tier_id":            util.UUIDToString(weak.ID),
		"tier_explicit":      false,
	})

	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       requester,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  requester,
		})
	if err != nil {
		t.Fatalf("sticky resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("sticky resolve parked; want an auto pick")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(weak.ID) {
		t.Fatalf("sticky resolve = %q, want warm weak tier %q, not strong tier %q (difficulty rose, but the turn is not fresh)",
			tierName423(t, s, res.tierID), weak.Name, strong.Name)
	}
}

// TestTier888_MinDifficultyKeepsWarmThread: min_difficulty still gates cold
// stickiness, but it does not evict an already-open warm conversation.
func TestTier888_MinDifficultyKeepsWarmThread(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m888 sticky gate rt")
	weak := s.tier(t, "m888-gate-weak", 0, rt, []string{"engineer"}, false, i32(60))
	strong := s.tier(t, "m888-gate-strong", 1, rt, []string{"engineer"}, false, i32(70))
	role := roleForPilot(t, s, "m888 gate role", "engineer")
	requester := util.MustParseUUID(s.fx.UserID)

	issueID := s.fx.Issue(t, "m888 gate issue", testutil.Cols{"priority": "low"})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	reply := s.fx.Comment(t, issueID, "reply", testutil.Cols{"parent_id": root})
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": root,
		"tier_id":            util.UUIDToString(weak.ID),
		"tier_explicit":      false,
	})
	setRoleMinDifficulty888(t, s, weak, "engineer", 2)

	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issueID), nil, TierTriggerOverride{
			Requester:       requester,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  requester,
		})
	if err != nil {
		t.Fatalf("sticky gate resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("sticky gate resolve parked; want an auto pick")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(weak.ID) {
		t.Fatalf("sticky gate resolve = %q, want warm weak tier %q, not strong tier %q",
			tierName423(t, s, res.tierID), weak.Name, strong.Name)
	}
}
