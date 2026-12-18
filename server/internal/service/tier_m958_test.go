package service

// M-958: sticky (issue, role) tier identity, warm-resume burst slots and the
// cache-preserving wait. These tests use the shared test DB harness; a missing
// DATABASE_URL skips them via sharedTestPool.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func m958Bind(t *testing.T, w *warm935Setup, boundBy string, tier db.ModelTier, member db.ModelTierMember) {
	t.Helper()
	_, err := w.s.qq.UpsertIssueRoleTierBinding(context.Background(), db.UpsertIssueRoleTierBindingParams{
		IssueID: util.MustParseUUID(w.issue), AgentID: w.eng.ID,
		TierID: tier.ID, TierMemberID: member.ID, BoundBy: boundBy,
	})
	if err != nil {
		t.Fatalf("upsert binding: %v", err)
	}
}

func m958WantTier(t *testing.T, res tierResolution, want db.ModelTier, what string) {
	t.Helper()
	if util.UUIDToString(res.tierID) != util.UUIDToString(want.ID) {
		t.Fatalf("%s: tier = %s, want %s", what, util.UUIDToString(res.tierID), want.Name)
	}
}

// Once bound, a later turn keeps the (issue, role) tier even though the cost
// ladder would pick the cheaper tier; an unhealthy bound tier lets it fall
// through, and an explicit pick rebinds the identity.
func TestM958_StickyTierIdentity(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()

	first := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, first, w.cheapTier, "unbound ladder")

	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	second := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, second, w.warmTier, "sticky reuse")

	// Failover opts out of warm affinity, and therefore of the sticky reuse.
	failover := w.resolve(t, TierTriggerOverride{SkipWarmAffinity: true})
	m958WantTier(t, failover, w.cheapTier, "failover opt-out")

	// A disabled bound tier is no longer healthy: go back to the ladder.
	if _, err := w.s.pool.Exec(ctx, `UPDATE model_tier SET enabled = false WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("disable bound tier: %v", err)
	}
	afterDisable := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, afterDisable, w.cheapTier, "disabled bound tier")

	// An explicit pick always rebinds, even to a tier just disabled for auto.
	task := db.AgentTaskQueue{
		IssueID: util.MustParseUUID(w.issue), AgentID: w.eng.ID,
		TierID: w.warmTier.ID, TierMemberID: w.warmMember.ID, TierExplicit: true,
	}
	w.s.svc.stampTierBinding(ctx, task, TierTriggerOverride{TierID: w.warmTier.ID})
	bound, err := w.s.qq.GetIssueRoleTierBinding(ctx, db.GetIssueRoleTierBindingParams{
		IssueID: util.MustParseUUID(w.issue), AgentID: w.eng.ID,
	})
	if err != nil {
		t.Fatalf("reload binding: %v", err)
	}
	if bound.BoundBy != "explicit" {
		t.Fatalf("bound_by = %s, want explicit", bound.BoundBy)
	}
}

// A manual-only tier bound by an explicit pick is never auto-reused for an
// agent/unknown requester (M-779/M-798); an Owner-triggered turn may reuse it.
func TestM958_ManualOnlyBindingGuard(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	m958Bind(t, w, "explicit", w.warmTier, w.warmMember)
	if _, err := w.s.pool.Exec(ctx, `UPDATE model_tier SET manual_only = true WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("set manual_only: %v", err)
	}

	agentTrigger := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, agentTrigger, w.cheapTier, "manual-only not auto-reused")

	owner := util.MustParseUUID(w.s.fx.UserID)
	ownerTrigger := w.resolve(t, TierTriggerOverride{Requester: owner})
	m958WantTier(t, ownerTrigger, w.warmTier, "owner may reuse manual-only")
}

// A full warm member pins the task until its cache window expires instead of
// dropping to a cold tier. is_warm_resume + warm_wait_until ride the stamp.
func TestM958_WarmQueuePinsToFullMember(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	w.seedWarmSession(t, "sess-m958-warm", nil)

	// Make the bound member hold exactly its one slot.
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier_member SET provider_slots = 1, resume_concurrency = 0 WHERE id = $1`, w.warmMember.ID); err != nil {
		t.Fatalf("set member slots: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status":         "running",
	})

	res := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, res, w.warmTier, "warm queue stays on bound tier")
	if !res.isWarmResume {
		t.Fatal("warm queue resolution must carry is_warm_resume")
	}
	if !res.warmWaitUntil.Valid || !res.warmWaitUntil.Time.After(time.Now()) {
		t.Fatalf("warm_wait_until = %v, want a future deadline", res.warmWaitUntil)
	}
	if w.s.svc.tierParkOverdue(db.AgentTaskQueue{
		IsWarmResume: true, WarmWaitUntil: res.warmWaitUntil,
		CreatedAt: pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	}) {
		t.Fatal("a warm-pinned row must not be park-overdue before its cache expires")
	}
}

// The claim fence grants resume_concurrency burst slots only to warm rows.
func TestM958_ClaimFenceWarmResumeBurst(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear members: %v", err)
	}
	member := seedTierMember(t, f.q, f.tierA, f.rtA, "m958", "m958-model", 0, 1)
	if _, err := f.pool.Exec(ctx,
		`UPDATE model_tier_member SET resume_concurrency = 1 WHERE id = $1`, member.ID); err != nil {
		t.Fatalf("set resume_concurrency: %v", err)
	}

	insertTask := func(status string, warm bool) pgtype.UUID {
		t.Helper()
		issueID := f.fx.Issue(t, "m958 fence issue")
		var id pgtype.UUID
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO agent_task_queue
				(agent_id, runtime_id, tier_id, tier_member_id, issue_id, status, priority, attempt, max_attempts, is_warm_resume)
			VALUES ($1, $2, $3, $4, $5, $6, 0, 1, 1, $7)
			RETURNING id`,
			f.agent.ID, member.RuntimeID, member.TierID, member.ID,
			util.MustParseUUID(issueID), status, warm).Scan(&id); err != nil {
			t.Fatalf("insert %s task: %v", status, err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id)
		})
		return id
	}
	over := func(id pgtype.UUID) bool {
		t.Helper()
		v, err := f.q.TierMemberTaskOverCapacity(ctx, id)
		if err != nil {
			t.Fatalf("capacity fence: %v", err)
		}
		return v
	}

	active := insertTask("running", false)
	fresh := insertTask("queued", false)
	warm := insertTask("queued", true)

	if !over(fresh) {
		t.Fatal("fresh task must be over capacity at provider_slots = 1")
	}
	if over(warm) {
		t.Fatal("warm task must fit in provider_slots + resume_concurrency = 2")
	}

	// A second active run fills the burst; now even the warm row is blocked.
	insertTask("running", false)
	if !over(warm) {
		t.Fatal("warm task must be over capacity at 2 active runs")
	}

	// With resume_concurrency = 0 (Freebuff) the warm row gets no extra slot.
	if _, err := f.pool.Exec(ctx,
		`UPDATE model_tier_member SET resume_concurrency = 0 WHERE id = $1`, member.ID); err != nil {
		t.Fatalf("clear resume_concurrency: %v", err)
	}
	if !over(warm) {
		t.Fatal("resume_concurrency = 0 must not grant an extra slot")
	}
	_ = active
}

// M-1009: a manual-only tier the caller already authorized refines to its
// warm member, while the auto ladder still never selects it. The warm
// session sits on the second member (position 1); position order alone
// would pick the first member.
func m1009ManualWarmSetup(t *testing.T) (*warm935Setup, db.ModelTierMember, db.ModelTier) {
	t.Helper()
	w := newWarm935Setup(t)
	ctx := context.Background()
	member2 := seedTierMember(t, w.s.qq, util.UUIDToString(w.warmTier.ID), util.UUIDToString(w.rtWarm), "warm935", "m-warm935", 1, 99)
	if _, err := w.s.pool.Exec(ctx, `UPDATE model_tier SET manual_only = true WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("set manual_only: %v", err)
	}
	tier, err := w.s.qq.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID: w.warmTier.ID, WorkspaceID: util.MustParseUUID(w.s.wsID),
	})
	if err != nil {
		t.Fatalf("reload tier: %v", err)
	}
	w.seedWarmSession(t, "sess-m1009-manual", testutil.Cols{
		"tier_member_id": util.UUIDToString(member2.ID),
	})
	return w, member2, tier
}

func TestM1009_ManualOnlyWarmMemberInTier(t *testing.T) {
	w, member2, tier := m1009ManualWarmSetup(t)
	ctx := context.Background()
	membersByTier, runtimes := w.s.svc.batchTierMembersAndRuntimes(ctx, []db.ModelTier{tier})
	res, ok := w.s.svc.warmMemberInTier(ctx, w.eng, tier, membersByTier, runtimes,
		util.MustParseUUID(w.issue), pgtype.UUID{})
	if !ok {
		t.Fatal("authorized manual-only tier must refine to its warm member")
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(member2.ID) {
		t.Fatalf("member = %s, want warm member2 %s", util.UUIDToString(res.memberID), util.UUIDToString(member2.ID))
	}
	if !res.isWarmResume {
		t.Fatal("warm member refinement must carry is_warm_resume")
	}
	// The same manual-only tier must never auto-resolve through the ladder.
	auto := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, auto, w.cheapTier, "manual-only never auto-resolves")
}

// An explicit stamp with issue context prefers the warm member (even on a
// manual-only tier the caller authorized) and stamps the warm-resume
// marks; skipping warmth restores plain position order.
func TestM1009_ExplicitStampPrefersWarmMember(t *testing.T) {
	w, member2, tier := m1009ManualWarmSetup(t)
	ctx := context.Background()
	res, err := w.s.svc.stampExplicitTierWarm(ctx, w.eng, tier,
		util.MustParseUUID(w.issue), pgtype.UUID{}, false)
	if err != nil {
		t.Fatalf("stamp explicit warm: %v", err)
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(member2.ID) {
		t.Fatalf("member = %s, want warm member2 %s", util.UUIDToString(res.memberID), util.UUIDToString(member2.ID))
	}
	if !res.isWarmResume {
		t.Fatal("explicit warm stamp must carry is_warm_resume")
	}
	if !res.warmWaitUntil.Valid {
		t.Fatal("explicit warm stamp must carry warm_wait_until")
	}
	cold, err := w.s.svc.stampExplicitTierWarm(ctx, w.eng, tier,
		util.MustParseUUID(w.issue), pgtype.UUID{}, true)
	if err != nil {
		t.Fatalf("stamp explicit skip-warm: %v", err)
	}
	if util.UUIDToString(cold.memberID) != util.UUIDToString(w.warmMember.ID) {
		t.Fatalf("skip-warm member = %s, want first-position member %s",
			util.UUIDToString(cold.memberID), util.UUIDToString(w.warmMember.ID))
	}
	if cold.isWarmResume {
		t.Fatal("skip-warm stamp must not carry is_warm_resume")
	}
}

// A warm member busy beyond its resume_concurrency burst falls back to the
// first free member in position order; when every member is full the
// explicit pick still parks (errNoExplicitTierCapacity).
func TestM1009_ExplicitStampWarmFullFallsBack(t *testing.T) {
	w, member2, tier := m1009ManualWarmSetup(t)
	ctx := context.Background()
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier_member SET provider_slots = 1, resume_concurrency = 0 WHERE id = $1`, member2.ID); err != nil {
		t.Fatalf("shrink warm member slots: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id": util.UUIDToString(tier.ID), "tier_member_id": util.UUIDToString(member2.ID),
		"status": "running",
	})
	res, err := w.s.svc.stampExplicitTierWarm(ctx, w.eng, tier,
		util.MustParseUUID(w.issue), pgtype.UUID{}, false)
	if err != nil {
		t.Fatalf("stamp explicit warm-full: %v", err)
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(w.warmMember.ID) {
		t.Fatalf("warm-full member = %s, want first-position member %s",
			util.UUIDToString(res.memberID), util.UUIDToString(w.warmMember.ID))
	}
	if res.isWarmResume {
		t.Fatal("position-order fallback must not carry is_warm_resume")
	}
	// Fill the remaining member too: the explicit pick must park, not fall back.
	if _, err := w.s.pool.Exec(ctx,
		`UPDATE model_tier_member SET provider_slots = 1, resume_concurrency = 0 WHERE id = $1`, w.warmMember.ID); err != nil {
		t.Fatalf("shrink first member slots: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id": util.UUIDToString(tier.ID), "tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status": "running",
	})
	if _, err := w.s.svc.stampExplicitTierWarm(ctx, w.eng, tier,
		util.MustParseUUID(w.issue), pgtype.UUID{}, false); err != errNoExplicitTierCapacity {
		t.Fatalf("all-full explicit stamp err = %v, want errNoExplicitTierCapacity", err)
	}
}

// M-1014: the enqueue-time warm lookup is keyed like the claim (runtime_id
// hard filter + provider-free canonical model preference). A bound member's
// older session must not be hidden by a newer session on another runtime or
// another model — and a provider-qualified prior model is the same identity
// as the bare model id.
func TestM1014_BoundWarmLookupKeyedAndCanonical(t *testing.T) {
	w := newWarm935Setup(t)
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)

	// Turn 1 on the bound warm member: prior model carries a provider prefix.
	w.seedWarmSession(t, "sess-bound-t1", testutil.Cols{
		"model_override": "provider/m-warm935",
		"completed_at":   testutil.Raw("now() - interval '10 minutes'"),
	})
	// A newer session on the same runtime with another model must lose the
	// model preference to the canonical match.
	w.seedWarmSession(t, "sess-other-model", testutil.Cols{
		"model_override": "someothermodel",
		"completed_at":   testutil.Raw("now() - interval '2 minutes'"),
	})
	// A newer turn on the cheap tier (different runtime) must not hide the
	// bound runtime's session either.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtCheap),
		"tier_id": util.UUIDToString(w.cheapTier.ID), "tier_member_id": util.UUIDToString(w.cheapMember.ID),
		"session_id": "sess-cheap-t2", "status": "completed", "model_override": "m-warm935",
		"completed_at": testutil.Raw("now() - interval '1 minute'"), "tier_explicit": false,
	})

	res := w.resolve(t, TierTriggerOverride{})
	m958WantTier(t, res, w.warmTier, "bound tier")
	if !res.isWarmResume || !res.warmWaitUntil.Valid {
		t.Fatalf("keyed bound lookup missed the warm session: isWarmResume=%v warmWaitUntil=%v", res.isWarmResume, res.warmWaitUntil)
	}
}
