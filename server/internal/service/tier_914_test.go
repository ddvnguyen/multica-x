package service

// M-914: 30–60s fail-fast, fallback to unrated/busy tiers, suppress failover
// error spam, shared (runtime_id, model) cooldown, quota-strike backoff.
//
// Items 1, 3 and 4 live here. Item 2 (explicit-retry fail-fast) is covered in
// server/pkg/agent/opencode_acp_test.go; the 150s blind-watchdog pin is in
// server/internal/daemon/config_test.go.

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

// TestM914_FallbackPicksUnknownTier is acceptance case 1: when every measured
// qualifying tier is cooling, the fallback tries unrated (quality NULL) tiers
// in idx order instead of returning errNoTierCapacity while they have free
// slots.
func TestM914_FallbackPicksUnknownTier(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "m914 rt")
	eng := s.agentWithRole(t, "m914 eng", rt, "engineer")
	measured := s.tier(t, "m914-measured", 0, rt, []string{"engineer"}, false, i32(60))
	unrated := s.tier(t, "m914-unrated", 1, rt, []string{"engineer"}, false, nil)
	s.selectTiers(t, eng, measured, unrated)

	// Member-level routing, like production: one member per tier.
	mustDeleteMembers(t, s.qq, measured.ID)
	mustDeleteMembers(t, s.qq, unrated.ID)
	mMeas := seedTierMember(t, s.qq, util.UUIDToString(measured.ID), util.UUIDToString(rt), "opencode", "model-m", 0, 1)
	mUnr := seedTierMember(t, s.qq, util.UUIDToString(unrated.ID), util.UUIDToString(rt), "dsh", "model-u", 0, 1)
	_ = mUnr
	if err := s.qq.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
		ID:            mMeas.ID,
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("cool measured member: %v", err)
	}

	// priority=high → required 52 on the engineer band: the measured 60
	// qualifies, the unrated tier (assumed 45) does not.
	issueID := s.fx.Issue(t, "m914 hard", testutil.Cols{
		"priority":      "high",
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(eng.ID),
	})
	res, err := s.svc.resolveAgentTierForIssue(ctx, eng, util.MustParseUUID(issueID), nil)
	if err != nil {
		t.Fatalf("resolve: %v (want the free unrated tier, not errNoTierCapacity)", err)
	}
	if got := tierName423(t, s, res.tierID); got != "m914-unrated" {
		t.Fatalf("resolved %s, want m914-unrated (cooling measured tier skipped)", got)
	}
	if !res.qualityFallback {
		t.Error("fallback = false, want true (unrated tier picked below the floor)")
	}
	if !res.qualityUnverified {
		t.Error("unverified = false, want true (picked tier has no measured quality)")
	}
}

func mustDeleteMembers(t *testing.T, q *db.Queries, tierID pgtype.UUID) {
	t.Helper()
	if err := q.DeleteModelTierMembersByTier(context.Background(), tierID); err != nil {
		t.Fatalf("delete members: %v", err)
	}
}

// TestM914_QuotaStrikeBackoffPinsSchedule is acceptance case 4 (part 2), pure
// form: consecutive unparsed quota/rate-limit strikes escalate 15m → 30m →
// 1h → 2h → 6h and stay capped.
func TestM914_QuotaStrikeBackoffPinsSchedule(t *testing.T) {
	t.Parallel()
	want := []time.Duration{
		15 * time.Minute, 30 * time.Minute, time.Hour, 2 * time.Hour, 6 * time.Hour, 6 * time.Hour,
	}
	for i, w := range want {
		if got := tierQuotaStrikeCooldown(int32(i + 1)); got != w {
			t.Errorf("strike %d = %s, want %s", i+1, got, w)
		}
	}
	if got := tierQuotaStrikeCooldown(0); got != 15*time.Minute {
		t.Errorf("strike 0 = %s, want the 15m floor", got)
	}
}

// TestM914_SharedCooldownAndStrikeEscalation is acceptance case 4 (part 1),
// DB form: arming a quota cooldown on one member cools the sibling members
// sharing its (runtime_id, model), and unparsed 429s escalate per strike
// while a parsed reset arms the stated instant and ends the streak.
func TestM914_SharedCooldownAndStrikeEscalation(t *testing.T) {
	qq, _, rtA, _, tierA, tierB := tierTestSetup(t, 1)
	ctx := context.Background()
	svc := newTierTestService(sharedTestPool(t), qq)
	_ = svc

	mustDeleteMembers(t, qq, util.MustParseUUID(tierA))
	mustDeleteMembers(t, qq, util.MustParseUUID(tierB))
	m1 := seedTierMember(t, qq, tierA, rtA, "opencode", "deepseek-flash-free", 0, 1)
	sib := seedTierMember(t, qq, tierB, rtA, "opencode", "deepseek-flash-free", 0, 1)
	other := seedTierMember(t, qq, tierB, rtA, "opencode", "other-model", 1, 1)

	task := db.AgentTaskQueue{TierMemberID: m1.ID}
	quota := taskfailure.ReasonAgentProviderQuotaLimit.String()
	unparsed := "opencode session/prompt failed: 429 slow down, try later"

	readCooldown := func(t *testing.T, id pgtype.UUID) (pgtype.Timestamptz, int32) {
		t.Helper()
		var until pgtype.Timestamptz
		var strikes int32
		if err := sharedTestPool(t).QueryRow(ctx,
			`SELECT cooldown_until, quota_strikes FROM model_tier_member WHERE id = $1`, id,
		).Scan(&until, &strikes); err != nil {
			t.Fatalf("read member: %v", err)
		}
		return until, strikes
	}

	// First unparsed strike: 15m on the failed member and its sibling.
	before := time.Now()
	if err := armTierCooldownInTx(ctx, qq, task, quota, unparsed, false); err != nil {
		t.Fatalf("arm strike 1: %v", err)
	}
	until1, strikes1 := readCooldown(t, m1.ID)
	if strikes1 != 1 {
		t.Fatalf("strikes = %d, want 1", strikes1)
	}
	if w := until1.Time.Sub(before); w < 14*time.Minute || w > 16*time.Minute {
		t.Fatalf("strike-1 window = %s, want ~15m", w)
	}
	untilSib, _ := readCooldown(t, sib.ID)
	if !untilSib.Valid || untilSib.Time.Sub(until1.Time).Abs() > time.Minute {
		t.Fatalf("sibling cooldown = %v, want the same deadline as the failed member %v", untilSib.Time, until1.Time)
	}
	if untilOther, _ := readCooldown(t, other.ID); untilOther.Valid {
		t.Fatalf("different-model member cooled to %v, want untouched", untilOther.Time)
	}

	// Second unparsed strike: 30m.
	before2 := time.Now()
	if err := armTierCooldownInTx(ctx, qq, task, quota, unparsed, false); err != nil {
		t.Fatalf("arm strike 2: %v", err)
	}
	until2, strikes2 := readCooldown(t, m1.ID)
	if strikes2 != 2 {
		t.Fatalf("strikes = %d, want 2", strikes2)
	}
	if w := until2.Time.Sub(before2); w < 29*time.Minute || w > 31*time.Minute {
		t.Fatalf("strike-2 window = %s, want ~30m", w)
	}

	// A refusal naming a precise reset arms that instant and ends the streak.
	if err := armTierCooldownInTx(ctx, qq, task, quota, tierFailoverQuotaMsg(), false); err != nil {
		t.Fatalf("arm parsed reset: %v", err)
	}
	until3, strikes3 := readCooldown(t, m1.ID)
	if strikes3 != 0 {
		t.Fatalf("strikes after parsed reset = %d, want 0", strikes3)
	}
	if w := time.Until(until3.Time); w < 30*time.Minute {
		t.Fatalf("parsed-reset window = %s, want the stated weekly reset", w)
	}

	// A usage-policy refusal keeps its 1h horizon and never touches strikes.
	if err := armTierCooldownInTx(ctx, qq, task, taskfailure.ReasonPromptPolicyRefused.String(), "policy says no", false); err != nil {
		t.Fatalf("arm policy refusal: %v", err)
	}
	until4, strikes4 := readCooldown(t, m1.ID)
	if strikes4 != 0 {
		t.Fatalf("strikes after policy refusal = %d, want 0", strikes4)
	}
	if w := time.Until(until4.Time); w < 50*time.Minute || w > 70*time.Minute {
		t.Fatalf("policy-refusal window = %s, want ~1h", w)
	}
}

// TestM914_FailoverParksOnBusy is acceptance case 3 (part 1): when every
// remaining non-cooling auto tier is only busy, failover enqueues a
// tier_parked=true replacement instead of dropping the turn — and the
// failure posts no red system comment.
func TestM914_FailoverParksOnBusy(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()

	// Tier B holds one slot; fill it with a running run so the failover
	// finds no free slot anywhere (A is about to cool).
	if _, err := f.pool.Exec(ctx, `UPDATE model_tier SET provider_slots = 1 WHERE id = $1`, f.tierB); err != nil {
		t.Fatalf("shrink tier B: %v", err)
	}
	var blockerID pgtype.UUID
	if err := f.pool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, status, priority) VALUES ($1, $2, $3, 'running', 1) RETURNING id`,
		util.MustParseUUID(f.agentID), util.MustParseUUID(f.rtB), util.MustParseUUID(f.tierB)).Scan(&blockerID); err != nil {
		t.Fatalf("insert blocker: %v", err)
	}
	t.Cleanup(func() { _, _ = f.q.CancelAgentTask(context.Background(), blockerID) })

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := util.UUIDToString(first.TierID); got != f.tierA {
		t.Fatalf("precondition: first run on tier %s, want idx-0 tier %s", got, f.tierA)
	}
	f.runTask(t, first.ID)
	f.failTask(t, first.ID, "quota exploded 429, no reset stated", taskfailure.ReasonAgentProviderQuotaLimit.String())

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after park-on-busy failover = %d, want exactly 1 parked replacement", len(queued))
	}
	replacement := queued[0]
	if !replacement.TierParked {
		t.Fatal("replacement is not tier_parked=true (busy tiers must park, not drop)")
	}
	if replacement.RuntimeID.Valid {
		t.Fatalf("parked replacement carries runtime %s, want runtimeless", util.UUIDToString(replacement.RuntimeID))
	}
	var systemComments int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM comment WHERE issue_id = $1 AND type = 'system'`, f.issueID).Scan(&systemComments); err != nil {
		t.Fatalf("count system comments: %v", err)
	}
	if systemComments != 0 {
		t.Fatalf("system comments = %d, want 0 (failover success suppresses the error flood)", systemComments)
	}
}

// TestM914_FailoverKeepsNamedOriginOnBlockedIssue is acceptance case 3
// (part 2): a human-triggered run keeps OriginNamed on failover, so the
// replacement stays admissible on a blocked issue; a derived run is still
// refused there (and keeps its error comment).
func TestM914_FailoverKeepsNamedOriginOnBlockedIssue(t *testing.T) {
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	quota := taskfailure.ReasonAgentProviderQuotaLimit.String()
	ws := util.MustParseUUID(f.workspaceID)
	agentID := util.MustParseUUID(f.agentID)

	blockerID := f.fx.Issue(t, "m914 blocker", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   f.agentID,
	})

	// Human-triggered run on a blocked issue: the replacement must land on
	// the next tier with no system comment.
	commentID := f.fx.Comment(t, f.issueID, "human: please do the thing")
	if err := AddIssueBlocker(ctx, f.q, ws, util.MustParseUUID(f.issueID), util.MustParseUUID(blockerID), "member", util.MustParseUUID(f.fx.UserID)); err != nil {
		t.Fatalf("add blocker: %v", err)
	}
	named, err := f.svc.EnqueueTaskForMention(ctx, f.issue, agentID, util.MustParseUUID(commentID), OriginNamed)
	if err != nil {
		t.Fatalf("named enqueue on blocked issue: %v (Named must stay admissible)", err)
	}
	f.runTask(t, named.ID)
	f.failTask(t, named.ID, "quota exploded 429, no reset stated", quota)

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("named failover produced %d runs, want 1 replacement on the next tier", len(queued))
	}
	if got := util.UUIDToString(queued[0].TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want tier B %s", got, f.tierB)
	}
	var systemComments int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM comment WHERE issue_id = $1 AND type = 'system'`, f.issueID).Scan(&systemComments); err != nil {
		t.Fatalf("count system comments: %v", err)
	}
	if systemComments != 0 {
		t.Fatalf("system comments = %d, want 0", systemComments)
	}

	// M-1089 1a: a failover replacement continues an already-admitted turn,
	// so even a derived run on a blocked issue fails over to the next tier
	// (while ErrIssueInTriage remains enforced).
	if err := f.q.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
		ID:            util.MustParseUUID(f.tierA),
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true},
	}); err != nil {
		t.Fatalf("reopen tier A: %v", err)
	}
	issue2ID := f.fx.Issue(t, "m914 blocked derived", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   f.agentID,
	})
	issue2, err := f.q.GetIssue(ctx, util.MustParseUUID(issue2ID))
	if err != nil {
		t.Fatalf("load issue2: %v", err)
	}
	derived, err := f.svc.EnqueueTaskForIssue(ctx, issue2)
	if err != nil {
		t.Fatalf("derived enqueue before blocking: %v", err)
	}
	if err := AddIssueBlocker(ctx, f.q, ws, util.MustParseUUID(issue2ID), util.MustParseUUID(blockerID), "member", util.MustParseUUID(f.fx.UserID)); err != nil {
		t.Fatalf("block issue2: %v", err)
	}
	f.runTask(t, derived.ID)
	f.failTask(t, derived.ID, "quota exploded 429, no reset stated", quota)

	var issue2Queued int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status IN ('queued', 'dispatched')`, issue2ID).Scan(&issue2Queued); err != nil {
		t.Fatalf("count issue2 runs: %v", err)
	}
	if issue2Queued != 1 {
		t.Fatalf("derived failover on blocked issue produced %d runs, want 1", issue2Queued)
	}
	var issue2Comments int
	if err := f.pool.QueryRow(ctx,
		`SELECT count(*) FROM comment WHERE issue_id = $1 AND type = 'system'`, issue2ID).Scan(&issue2Comments); err != nil {
		t.Fatalf("count issue2 comments: %v", err)
	}
	if issue2Comments != 0 {
		t.Fatalf("issue2 system comments = %d, want 0 (failover succeeded)", issue2Comments)
	}
}
