package service

// M-935 warm-session affinity: a warm member holding the conversation's
// session beats the cheaper cost ladder when the daemon would resume it;
// cold/cooling/full/offline/floor/policy/ceiling/failure sources fall back
// to the ladder. Failover replacements never use affinity, and the auto
// ladder never auto-resolves a manual-only tier; an already-authorized
// tier (explicit pick, owner-gated thread preference) may still refine to
// its warm member inside the tier (M-1009, see tier_m958_test.go).

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// warm935Setup builds an engineer agent selecting a cheap tier (idx 0,
// cost 1) and a warm tier (idx 1, cost 10), each with one member on its own
// runtime. The ladder alone always picks cheap; affinity to a warm session
// on the warm tier is the only thing that can move the pick.
type warm935Setup struct {
	s           *tier423Setup
	eng         db.Agent
	cheapTier   db.ModelTier
	warmTier    db.ModelTier
	cheapMember db.ModelTierMember
	warmMember  db.ModelTierMember
	rtCheap     pgtype.UUID
	rtWarm      pgtype.UUID
	issue       string
}

func newWarm935Setup(t *testing.T) *warm935Setup {
	t.Helper()
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rtCheap := s.runtime(t, "warm935 cheap rt")
	rtWarm := s.runtime(t, "warm935 warm rt")
	_ = ctx
	eng := s.agentWithRole(t, "warm935 eng", rtCheap, "engineer")
	cheap := s.tier(t, "warm935-cheap", 0, rtCheap, []string{"engineer"}, false, i32(60))
	warm := s.tier(t, "warm935-warm", 1, rtWarm, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, cheap, warm)
	setTierCost888(t, s, cheap, "1")
	setTierCost888(t, s, warm, "10")
	// Same model on both members so the model gate cannot discriminate;
	// only the session decides.
	cheapMember := seedTierMember(t, s.qq, util.UUIDToString(cheap.ID), util.UUIDToString(rtCheap), "warm935", "m-warm935", 0, 99)
	warmMember := seedTierMember(t, s.qq, util.UUIDToString(warm.ID), util.UUIDToString(rtWarm), "warm935", "m-warm935", 0, 99)
	// Reload the agent row after selectTiers so UseTiers/selections agree.
	eng, err := s.qq.GetAgent(ctx, eng.ID)
	if err != nil {
		t.Fatalf("reload agent: %v", err)
	}
	issue := s.fx.Issue(t, "warm935 issue", testutil.Cols{"priority": "low"})
	return &warm935Setup{s: s, eng: eng, cheapTier: cheap, warmTier: warm,
		cheapMember: cheapMember, warmMember: warmMember,
		rtCheap: rtCheap, rtWarm: rtWarm, issue: issue}
}

// seedWarm935Session records a completed run holding sessionID on the warm
// member. over tweaks the row (failure, age, context size).
func (w *warm935Setup) seedWarmSession(t *testing.T, sessionID string, over testutil.Cols) {
	t.Helper()
	cols := testutil.Cols{
		"issue_id":       w.issue,
		"runtime_id":     util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"session_id":     sessionID,
		"status":         "completed",
		"model_override": "m-warm935",
		"completed_at":   testutil.Raw("now()"),
		"tier_explicit":  false,
	}
	for k, v := range over {
		cols[k] = v
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), cols)
}

func (w *warm935Setup) resolve(t *testing.T, override TierTriggerOverride) tierResolution {
	t.Helper()
	res, err := w.s.svc.resolveAgentTierForIssueWithOverride(context.Background(),
		w.eng, util.MustParseUUID(w.issue), nil, override)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return res
}

func wantTier935(t *testing.T, w *warm935Setup, res tierResolution, tier db.ModelTier, member db.ModelTierMember, what string) {
	t.Helper()
	if util.UUIDToString(res.tierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("%s: tier = %s, want %s", what, tierName423(t, w.s, res.tierID), tier.Name)
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(member.ID) {
		t.Fatalf("%s: member = %s, want warm member", what, util.UUIDToString(res.memberID))
	}
	if res.qualityFallback {
		t.Fatalf("%s: warm pick must not stamp qualityFallback", what)
	}
}

func TestWarmAffinity_WarmBeatsCheaper(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-warm-1", nil)
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.warmTier, w.warmMember, "warm beats cheaper")
}

func TestWarmAffinity_InflightBeatsCheaper(t *testing.T) {
	w := newWarm935Setup(t)
	// A queued run stamped on the warm member, no session yet.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status":         "queued",
	})
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.warmTier, w.warmMember, "in-flight beats cheaper")
}

func TestWarmAffinity_ColdFallsBackToLadder(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-cold", testutil.Cols{
		"completed_at": testutil.Raw("now() - interval '2 hours'"),
	})
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "cold falls back")
}

func TestWarmAffinity_CoolingMemberFallsBack(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-cooling", nil)
	if err := w.s.qq.SetModelTierMemberCooldown(context.Background(), db.SetModelTierMemberCooldownParams{
		ID:            w.warmMember.ID,
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(15 * time.Minute), Valid: true},
	}); err != nil {
		t.Fatalf("cooldown: %v", err)
	}
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "cooling falls back")
}

func TestWarmAffinity_FullMemberWaits(t *testing.T) {
	w := newWarm935Setup(t)
	// Shrink the warm member to one slot and occupy it with a running row.
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier_member SET provider_slots = 1 WHERE id = $1`, w.warmMember.ID); err != nil {
		t.Fatalf("shrink slots: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status":         "running",
	})
	w.seedWarmSession(t, "sess-full", nil)
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.warmTier, w.warmMember, "full warm member pins until its cache expires")
	if !res.isWarmResume || !res.warmWaitUntil.Valid || !res.warmWaitUntil.Time.After(time.Now()) {
		t.Fatalf("busy warm member must carry is_warm_resume and a future warm_wait_until: %+v", res)
	}
}

func TestWarmAffinity_OfflineRuntimeFallsBack(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-offline", nil)
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE agent_runtime SET status = 'offline' WHERE id = $1`, util.UUIDToString(w.rtWarm)); err != nil {
		t.Fatalf("offline runtime: %v", err)
	}
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "offline falls back")
}

func TestWarmAffinity_RaisedDifficultyKeepsWarm(t *testing.T) {
	w := newWarm935Setup(t)
	// Warm tier quality 50, cheap tier quality 62: an urgent task raises the
	// fresh floor above the warm tier, but an already-open session stays.
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier SET quality = 50 WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("weaken warm tier: %v", err)
	}
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier SET quality = 62 WHERE id = $1`, w.cheapTier.ID); err != nil {
		t.Fatalf("strengthen cheap tier: %v", err)
	}
	w.seedWarmSession(t, "sess-difficulty", nil)
	urgent := w.s.fx.Issue(t, "warm935 urgent", testutil.Cols{"priority": "urgent"})
	// Re-stamp the warm session onto the urgent issue: affinity reads the
	// session for this issue, so move the row.
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE agent_task_queue SET issue_id = $1 WHERE issue_id = $2`,
		util.MustParseUUID(urgent), util.MustParseUUID(w.issue)); err != nil {
		t.Fatalf("move session: %v", err)
	}
	res, err := w.s.svc.resolveAgentTierForIssueWithOverride(context.Background(),
		w.eng, util.MustParseUUID(urgent), nil, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.warmTier.ID) {
		t.Fatalf("raised difficulty = %s, want warm935-warm (warm session is not a fresh pick)", tierName423(t, w.s, res.tierID))
	}
	if !res.isWarmResume {
		t.Fatal("below-floor warm reuse must carry is_warm_resume")
	}
}

func TestWarmAffinity_AlwaysNewSkips(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-always-new", nil)
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE agent SET runtime_config = '{"session_policy":{"policy":"always_new"}}' WHERE id = $1`, w.eng.ID); err != nil {
		t.Fatalf("always_new: %v", err)
	}
	var err error
	w.eng, err = w.s.qq.GetAgent(context.Background(), w.eng.ID)
	if err != nil {
		t.Fatalf("reload agent: %v", err)
	}
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "always_new skips")
}

func TestWarmAffinity_OverCeilingSkips(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-ceiling", testutil.Cols{
		"result": testutil.Raw(`'{"last_context_tokens": 300000}'::jsonb`),
	})
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "over ceiling skips")
}

func TestWarmAffinity_TierFailureSkips(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-quota", testutil.Cols{
		"status":         "failed",
		"failure_reason": taskfailure.ReasonAgentProviderQuotaLimit.String(),
	})
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "tier failure skips")
}

func TestWarmAffinity_SkipFlagSkips(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-skip", nil)
	res := w.resolve(t, TierTriggerOverride{SkipWarmAffinity: true})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "failover opt-out skips")
}

func TestWarmAffinity_ManualWarmTierNeverPicked(t *testing.T) {
	w := newWarm935Setup(t)
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier SET manual_only = true WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("manual_only: %v", err)
	}
	w.seedWarmSession(t, "sess-manual", nil)
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "manual-only warm never picked")
}

func TestWarmAffinity_ExplicitPickUnchanged(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-explicit", nil)
	requester := util.MustParseUUID(w.s.fx.UserID)
	res, _, _, err := w.s.svc.applyTierResolutionWithOverride(context.Background(),
		w.eng, util.MustParseUUID(w.issue), nil,
		TierTriggerOverride{TierID: w.cheapTier.ID, Requester: requester}, requester)
	if err != nil {
		t.Fatalf("explicit resolve: %v", err)
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.cheapTier.ID) {
		t.Fatalf("explicit pick = %s, want warm935-cheap", tierName423(t, w.s, res.tierID))
	}
}

func TestWarmAffinity_RoleTwoMemberKeepsMember(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rtA := s.runtime(t, "warm935 role rtA")
	rtB := s.runtime(t, "warm935 role rtB")
	role := roleForPilot(t, s, "warm935 role", "engineer")
	tier := s.tier(t, "warm935-2m", 0, rtA, []string{"engineer"}, false, i32(60))
	if _, err := s.pool.Exec(ctx, `UPDATE model_tier SET cost = 1 WHERE id = $1`, tier.ID); err != nil {
		t.Fatalf("cost: %v", err)
	}
	m1 := seedTierMember(t, s.qq, util.UUIDToString(tier.ID), util.UUIDToString(rtA), "warm935", "m-warm935-2m", 0, 99)
	m2 := seedTierMember(t, s.qq, util.UUIDToString(tier.ID), util.UUIDToString(rtB), "warm935", "m-warm935-2m", 1, 99)
	issue := s.fx.Issue(t, "warm935 role issue", testutil.Cols{"priority": "low"})
	// Warm session behind the SECOND member.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"issue_id": issue, "runtime_id": util.UUIDToString(rtB),
		"tier_id":        util.UUIDToString(tier.ID),
		"tier_member_id": util.UUIDToString(m2.ID),
		"session_id":     "sess-role-2m",
		"status":         "completed",
		"model_override": "m-warm935-2m",
		"completed_at":   testutil.Raw("now()"),
	})
	res, err := s.svc.resolveRoleTierWithOverride(ctx, role, "engineer", util.MustParseUUID(issue), nil, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("role resolve: %v", err)
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(m2.ID) {
		t.Fatalf("role member = %s, want second member %s (ladder alone picks %s)",
			util.UUIDToString(res.memberID), util.UUIDToString(m2.ID), util.UUIDToString(m1.ID))
	}
}

func TestWarmAffinity_RoleThreadKeepsTierPicksWarmMember(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rtA := s.runtime(t, "warm935 thread rtA")
	rtB := s.runtime(t, "warm935 thread rtB")
	role := roleForPilot(t, s, "warm935 thread role", "engineer")
	tier := s.tier(t, "warm935-thread", 0, rtA, []string{"engineer"}, false, i32(60))
	if _, err := s.pool.Exec(ctx, `UPDATE model_tier SET cost = 1 WHERE id = $1`, tier.ID); err != nil {
		t.Fatalf("cost: %v", err)
	}
	_ = seedTierMember(t, s.qq, util.UUIDToString(tier.ID), util.UUIDToString(rtA), "warm935", "m-warm935-th", 0, 99)
	m2 := seedTierMember(t, s.qq, util.UUIDToString(tier.ID), util.UUIDToString(rtB), "warm935", "m-warm935-th", 1, 99)
	requester := util.MustParseUUID(s.fx.UserID)
	issue := s.fx.Issue(t, "warm935 thread issue", testutil.Cols{"priority": "low"})
	root := s.fx.Comment(t, issue, "root", testutil.Cols{})
	reply := s.fx.Comment(t, issue, "reply", testutil.Cols{"parent_id": root})
	// Thread history ran on this tier; the warm session sits on member 2.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"issue_id": issue, "runtime_id": util.UUIDToString(rtB),
		"trigger_comment_id": root,
		"tier_id":            util.UUIDToString(tier.ID),
		"tier_member_id":     util.UUIDToString(m2.ID),
		"session_id":         "sess-thread-warm",
		"status":             "completed",
		"model_override":     "m-warm935-th",
		"completed_at":       testutil.Raw("now()"),
	})
	res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
		util.MustParseUUID(issue), nil, TierTriggerOverride{
			Requester:       requester,
			ThreadCommentID: util.MustParseUUID(reply),
			ThreadAuthorID:  requester,
		})
	if err != nil {
		t.Fatalf("thread resolve: %v", err)
	}
	if parked.Valid && parked.Bool {
		t.Fatal("thread resolve parked; want an auto pick")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(tier.ID) {
		t.Fatalf("thread tier = %s, want warm935-thread", tierName423(t, s, res.tierID))
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(m2.ID) {
		t.Fatalf("thread member = %s, want warm member %s", util.UUIDToString(res.memberID), util.UUIDToString(m2.ID))
	}
}

func TestWarmAffinity_MemberRepointedToOtherRuntimeFallsBack(t *testing.T) {
	w := newWarm935Setup(t)
	w.seedWarmSession(t, "sess-repoint", nil)
	// The warm member moves to another runtime: the session behind it is a
	// cold cache even though the tier, model and idle window still match.
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier_member SET runtime_id = $1 WHERE id = $2`,
		util.MustParseUUID(util.UUIDToString(w.rtCheap)), w.warmMember.ID); err != nil {
		t.Fatalf("repoint member: %v", err)
	}
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "repointed member falls back")
}

func TestWarmAffinity_InflightOldModelFallsBack(t *testing.T) {
	w := newWarm935Setup(t)
	// A queued run stamped with the old model while its member was already
	// reconfigured: resuming would miss the provider cache.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"model_override": "m-stale-model",
		"status":         "queued",
	})
	res := w.resolve(t, TierTriggerOverride{})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "in-flight old model falls back")
}

func TestWarmAffinity_ThreadScopedInflightOtherThreadSkips(t *testing.T) {
	w := newWarm935Setup(t)
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE agent_runtime SET session_policy = '{"scope":"thread"}' WHERE id = $1`,
		util.MustParseUUID(util.UUIDToString(w.rtWarm))); err != nil {
		t.Fatalf("thread scope: %v", err)
	}
	rootA := w.s.fx.Comment(t, w.issue, "thread A", testutil.Cols{})
	rootB := w.s.fx.Comment(t, w.issue, "thread B", testutil.Cols{})
	// The in-flight run lives on another thread: a different conversation.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"trigger_comment_id": rootA,
		"tier_id":            util.UUIDToString(w.warmTier.ID),
		"tier_member_id":     util.UUIDToString(w.warmMember.ID),
		"status":             "queued",
	})
	res := w.resolve(t, TierTriggerOverride{ThreadCommentID: util.MustParseUUID(rootB)})
	wantTier935(t, w, res, w.cheapTier, w.cheapMember, "other-thread in-flight skips")
}
