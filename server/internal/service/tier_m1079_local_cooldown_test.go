package service

// M-1079: a local tier (quota_kinds contains "local") must never arm a
// quota-style cooldown, strike, or sibling propagation — it has no provider
// quota window to wait out. Failover instead excludes the failed member
// explicitly for the rest of the chain.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func markTierLocal(t *testing.T, pool *pgxpool.Pool, tierID string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE model_tier SET quota_kinds = ARRAY['local'] WHERE id = $1`, tierID); err != nil {
		t.Fatalf("mark tier %s local: %v", tierID, err)
	}
}

func memberCooldownAndStrikes(t *testing.T, pool *pgxpool.Pool, id pgtype.UUID) (pgtype.Timestamptz, int32, int32) {
	t.Helper()
	var until pgtype.Timestamptz
	var quotaStrikes, idleStrikes int32
	if err := pool.QueryRow(context.Background(),
		`SELECT cooldown_until, quota_strikes, idle_watchdog_strikes FROM model_tier_member WHERE id = $1`, id).
		Scan(&until, &quotaStrikes, &idleStrikes); err != nil {
		t.Fatalf("read member %s: %v", util.UUIDToString(id), err)
	}
	return until, quotaStrikes, idleStrikes
}

func tierLevelCooldown(t *testing.T, pool *pgxpool.Pool, tierID string) pgtype.Timestamptz {
	t.Helper()
	var until pgtype.Timestamptz
	if err := pool.QueryRow(context.Background(),
		`SELECT cooldown_until FROM model_tier WHERE id = $1`, tierID).Scan(&until); err != nil {
		t.Fatalf("read tier cooldown: %v", err)
	}
	return until
}

// Cases (a), (c), (d): quota/capacity and runtime-recovery failures arm
// nothing on a local tier (no cooldown, no strikes, no propagation to a
// sibling sharing (runtime, model)), while a cloud tier arms as before.
func TestM1079_LocalTierArmsNoCooldownCloudStillArms(t *testing.T) {
	qq, _, rtA, _, tierA, tierB := tierTestSetup(t, 99)
	pool := sharedTestPool(t)
	ctx := context.Background()

	markTierLocal(t, pool, tierA)
	mustDeleteMembers(t, qq, util.MustParseUUID(tierA))
	mustDeleteMembers(t, qq, util.MustParseUUID(tierB))
	local := seedTierMember(t, qq, tierA, rtA, "dsh", "local-model", 0, 99)
	sibling := seedTierMember(t, qq, tierB, rtA, "dsh", "local-model", 0, 99)

	localTask := db.AgentTaskQueue{TierID: util.MustParseUUID(tierA), TierMemberID: local.ID}
	quota := taskfailure.ReasonAgentProviderQuotaLimit.String()
	unparsed := "provider returned 429 slow down, try later"

	if err := armTierCooldownInTx(ctx, qq, localTask, quota, unparsed, false); err != nil {
		t.Fatalf("arm local quota: %v", err)
	}
	if until, strikes, _ := memberCooldownAndStrikes(t, pool, local.ID); until.Valid || strikes != 0 {
		t.Fatalf("local member after quota arm: cooldown=%v quota_strikes=%d, want none/0", until.Time, strikes)
	}
	if until, _, _ := memberCooldownAndStrikes(t, pool, sibling.ID); until.Valid {
		t.Fatalf("sibling member cooled to %v by a local quota failure, want untouched", until.Time)
	}
	if until := tierLevelCooldown(t, pool, tierA); until.Valid {
		t.Fatalf("local tier-level cooldown armed to %v, want NULL", until.Time)
	}

	// runtime_recovery arms nothing on any tier (M-1079 correction): a
	// daemon restart is runtime health, not quota — the resolver gates on
	// live runtime health instead of a timed penalty.
	if err := armTierCooldownInTx(ctx, qq, localTask,
		taskfailure.ReasonRuntimeRecovery.String(), "daemon restarted while task was in flight", false); err != nil {
		t.Fatalf("arm local runtime_recovery: %v", err)
	}
	if until, strikes, _ := memberCooldownAndStrikes(t, pool, local.ID); until.Valid || strikes != 0 {
		t.Fatalf("local member after runtime_recovery arm: cooldown=%v quota_strikes=%d, want none/0", until.Time, strikes)
	}

	// (d) Cloud regression: the same quota failure on the non-local tier
	// arms the member cooldown and counts a strike, exactly as before —
	// but a cloud runtime_recovery arms nothing either.
	cloudTask := db.AgentTaskQueue{TierID: util.MustParseUUID(tierB), TierMemberID: sibling.ID}
	if err := armTierCooldownInTx(ctx, qq, cloudTask,
		taskfailure.ReasonRuntimeRecovery.String(), "daemon restarted while task was in flight", false); err != nil {
		t.Fatalf("arm cloud runtime_recovery: %v", err)
	}
	if until, strikes, _ := memberCooldownAndStrikes(t, pool, sibling.ID); until.Valid || strikes != 0 {
		t.Fatalf("cloud member after runtime_recovery arm: cooldown=%v strikes=%d, want none/0 (runtime health is not quota)", until.Time, strikes)
	}
	if err := armTierCooldownInTx(ctx, qq, cloudTask, quota, unparsed, false); err != nil {
		t.Fatalf("arm cloud quota: %v", err)
	}
	if until, strikes, _ := memberCooldownAndStrikes(t, pool, sibling.ID); !until.Valid || strikes != 1 {
		t.Fatalf("cloud member after quota arm: cooldown valid=%v strikes=%d, want armed/1", until.Valid, strikes)
	}
}

// Cases (b), (e): a zero-output idle-watchdog stop on a local member arms
// no cooldown and no idle strike, yet the run still fails over — exactly
// one replacement, on the next tier's member, with the failed member
// recorded in the chain history for exclusion.
func TestM1079_LocalIdleWatchdogNoCooldownStillFailsOver(t *testing.T) {
	ctx := context.Background()
	f, memberA, memberB := tierMemberFailoverFixture(t)
	markTierLocal(t, f.pool, f.tierA)

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := util.UUIDToString(first.TierMemberID); got != util.UUIDToString(memberA.ID) {
		t.Fatalf("precondition: first run member = %s, want local member %s", got, util.UUIDToString(memberA.ID))
	}
	f.runTask(t, first.ID)
	if _, _, err := f.svc.FailTaskWithReport(ctx, first.ID, protocol.TaskFailRequest{
		Error:              "agent produced no first message and no tool call within 2m0s; force-stopped by first-output watchdog",
		FailureReason:      taskfailure.ReasonIdleWatchdog.String(),
		NoToolCallsStarted: true,
		OutputBytes:        0,
	}); err != nil {
		t.Fatalf("FailTaskWithReport: %v", err)
	}

	if until, _, idleStrikes := memberCooldownAndStrikes(t, f.pool, memberA.ID); until.Valid || idleStrikes != 0 {
		t.Fatalf("local member after idle watchdog: cooldown=%v idle_strikes=%d, want none/0", until.Time, idleStrikes)
	}

	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want next tier %s (local member must not be re-picked)", got, f.tierB)
	}
	if got := util.UUIDToString(replacement.TierMemberID); got != util.UUIDToString(memberB.ID) {
		t.Fatalf("replacement member = %s, want %s", got, util.UUIDToString(memberB.ID))
	}
	chain := failoverChainFromContext(replacement.Context)
	if len(chain.History) != 1 || chain.History[0].MemberID != util.UUIDToString(memberA.ID) {
		t.Fatalf("replacement history = %+v, want one hop naming the failed local member", chain.History)
	}
}

// Amendment 3 (memberful): excluding one failed member leaves its healthy
// sibling on the same tier resolvable; excluding the last member drops
// the tier entirely instead of falling into the memberless legacy path.
func TestM1079_ResolverExcludesMemberNotSiblings(t *testing.T) {
	qq, agent, rtA, _, tierA, tierB := tierTestSetup(t, 99)
	pool := sharedTestPool(t)
	svc := newTierTestService(pool, qq)
	ctx := context.Background()

	mustDeleteMembers(t, qq, util.MustParseUUID(tierA))
	mustDeleteMembers(t, qq, util.MustParseUUID(tierB))
	mA1 := seedTierMember(t, qq, tierA, rtA, "dsh", "model-a1", 0, 99)
	mA2 := seedTierMember(t, qq, tierA, rtA, "dsh", "model-a2", 1, 99)
	seedTierMember(t, qq, tierB, rtA, "dsh", "model-b", 0, 99)

	res, err := svc.resolveAgentTierForIssueWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{
		SkipWarmAffinity: true,
		ExcludeMemberIDs: map[string]bool{util.UUIDToString(mA1.ID): true},
	})
	if err != nil {
		t.Fatalf("resolve with excluded member: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != tierA {
		t.Fatalf("resolved tier = %s, want tier A %s (sibling member stays eligible)", got, tierA)
	}
	if got := util.UUIDToString(res.memberID); got != util.UUIDToString(mA2.ID) {
		t.Fatalf("resolved member = %s, want sibling %s, not excluded %s", got, util.UUIDToString(mA2.ID), util.UUIDToString(mA1.ID))
	}

	// Excluding every member of tier A drops the tier (no legacy re-pick).
	res, err = svc.resolveAgentTierForIssueWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{
		SkipWarmAffinity: true,
		ExcludeMemberIDs: map[string]bool{
			util.UUIDToString(mA1.ID): true,
			util.UUIDToString(mA2.ID): true,
		},
	})
	if err != nil {
		t.Fatalf("resolve with all tier-A members excluded: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != tierB {
		t.Fatalf("resolved tier = %s, want tier B %s once every tier-A member is excluded", got, tierB)
	}
}

// Case (h): a legacy memberless tier is excluded by tier_id (its hop has
// no member_id).
func TestM1079_LegacyMemberlessTierExcludedByTierID(t *testing.T) {
	qq, agent, _, _, tierA, tierB := tierTestSetup(t, 99)
	pool := sharedTestPool(t)
	svc := newTierTestService(pool, qq)
	ctx := context.Background()

	mustDeleteMembers(t, qq, util.MustParseUUID(tierA))
	mustDeleteMembers(t, qq, util.MustParseUUID(tierB))

	// Control: legacy tier A resolves first with no exclusion.
	res, err := svc.resolveAgentTierForIssueWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("control resolve: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != tierA {
		t.Fatalf("control resolved tier = %s, want legacy tier A %s", got, tierA)
	}

	res, err = svc.resolveAgentTierForIssueWithOverride(ctx, agent, pgtype.UUID{}, nil, TierTriggerOverride{
		SkipWarmAffinity: true,
		ExcludeTierIDs:   map[string]bool{util.UUIDToString(util.MustParseUUID(tierA)): true},
	})
	if err != nil {
		t.Fatalf("resolve with legacy tier A excluded: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != tierB {
		t.Fatalf("resolved tier = %s, want tier B %s (excluded legacy tier must not re-pick)", got, tierB)
	}
}

// Case (f): a Role failover replacement triggered from a comment whose
// thread history ran on the failed local member must not re-pick that
// member via the M-662 thread preference.
func TestM1079_RoleThreadPreferenceSkipsExcludedMember(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "m1079 rt")

	local := s.tier(t, "m1079-local", 0, rt, []string{"engineer"}, false, i32(60))
	cloud := s.tier(t, "m1079-cloud", 1, rt, []string{"engineer"}, false, i32(60))
	markTierLocal(t, s.pool, util.UUIDToString(local.ID))
	mLocal := seedTierMember(t, s.qq, util.UUIDToString(local.ID), util.UUIDToString(rt), "dsh", "local-model", 0, 99)
	mCloud := seedTierMember(t, s.qq, util.UUIDToString(cloud.ID), util.UUIDToString(rt), "dsh", "cloud-model", 0, 99)

	role := roleForPilot(t, s, "m1079 engineer role", "engineer")
	requester := util.MustParseUUID(s.fx.UserID)
	issueID := s.fx.Issue(t, "m1079 thread issue", testutil.Cols{})
	root := s.fx.Comment(t, issueID, "root", testutil.Cols{})
	reply := s.fx.Comment(t, issueID, "reply", testutil.Cols{"parent_id": root})

	// The Role's own earlier run in this thread, on the local member.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		"runtime_id":         util.UUIDToString(rt),
		"issue_id":           issueID,
		"trigger_comment_id": root,
		"comment_thread_id":  root,
		"tier_id":            util.UUIDToString(local.ID),
		"tier_member_id":     util.UUIDToString(mLocal.ID),
	})

	resolve := func(override TierTriggerOverride) (tierResolution, pgtype.Bool) {
		res, parked, _, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID,
			util.MustParseUUID(issueID), nil, override)
		if err != nil {
			t.Fatalf("role resolve in thread: %v", err)
		}
		return res, parked
	}

	// Control: without exclusions the thread preference keeps the local tier.
	res, parked := resolve(TierTriggerOverride{
		Requester:       requester,
		ThreadCommentID: util.MustParseUUID(reply),
		ThreadAuthorID:  requester,
	})
	if parked.Valid && parked.Bool {
		t.Fatal("control resolve parked; want the thread's local tier")
	}
	if got := util.UUIDToString(res.tierID); got != util.UUIDToString(local.ID) {
		t.Fatalf("control resolved tier = %s, want thread tier %s", tierName423(t, s, res.tierID), local.Name)
	}

	// Failover: the thread's member is excluded — resolution must fall
	// through to the cloud member, never back onto the local one.
	res, parked = resolve(TierTriggerOverride{
		Requester:        requester,
		ThreadCommentID:  util.MustParseUUID(reply),
		ThreadAuthorID:   requester,
		SkipWarmAffinity: true,
		ExcludeMemberIDs: map[string]bool{util.UUIDToString(mLocal.ID): true},
	})
	if parked.Valid && parked.Bool {
		t.Fatal("failover resolve parked; want the cloud tier")
	}
	if got := util.UUIDToString(res.tierID); got != util.UUIDToString(cloud.ID) {
		t.Fatalf("failover resolved tier = %s, want %s (excluded local member must not re-pick via thread preference)", tierName423(t, s, res.tierID), cloud.Name)
	}
	if got := util.UUIDToString(res.memberID); got != util.UUIDToString(mCloud.ID) {
		t.Fatalf("failover resolved member = %s, want cloud member %s", got, util.UUIDToString(mCloud.ID))
	}
}

// Case (g): hasParkableFailoverTier honours exclusions (an excluded local
// member left as the only non-cooling route is not parkable), and the
// restamp helper rebuilds the exclude sets from a replacement's history.
func TestM1079_ParkableAndRestampExclusions(t *testing.T) {
	ctx := context.Background()
	f, memberA, memberB := tierMemberFailoverFixture(t)
	markTierLocal(t, f.pool, f.tierA)

	// Cool tier B's only member: the local member is then the only
	// non-cooling route.
	if err := f.q.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
		ID:            memberB.ID,
		CooldownUntil: pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true},
	}); err != nil {
		t.Fatalf("cool member B: %v", err)
	}
	if !f.svc.hasParkableFailoverTier(ctx, f.agent, f.issue, TierTriggerOverride{}) {
		t.Fatal("precondition: without exclusions the local member looks parkable")
	}
	excluded := TierTriggerOverride{ExcludeMemberIDs: map[string]bool{util.UUIDToString(memberA.ID): true}}
	if f.svc.hasParkableFailoverTier(ctx, f.agent, f.issue, excluded) {
		t.Fatal("hasParkableFailoverTier = true with the only non-cooling member excluded, want false")
	}

	// Restamp reconstruction: a failover replacement's context history
	// rebuilds the same member-level exclusion; a legacy hop (no member)
	// rebuilds a tier-level one.
	history := []failoverChainHop{
		{TierID: f.tierA, MemberID: util.UUIDToString(memberA.ID)},
		{TierID: f.tierB},
	}
	raw, err := json.Marshal(map[string]any{
		"failover_of_task_id": "00000000-0000-0000-0000-000000000001",
		"failover_attempt":    3,
		"failover_history":    history,
	})
	if err != nil {
		t.Fatalf("marshal history context: %v", err)
	}
	task := db.AgentTaskQueue{Context: raw}
	var override TierTriggerOverride
	applyFailoverHistoryExclusions(&override, task)
	if !override.ExcludeMemberIDs[util.UUIDToString(memberA.ID)] {
		t.Fatalf("rebuilt member exclusions = %v, want %s", override.ExcludeMemberIDs, util.UUIDToString(memberA.ID))
	}
	if !override.ExcludeTierIDs[f.tierB] {
		t.Fatalf("rebuilt tier exclusions = %v, want %s (legacy hop)", override.ExcludeTierIDs, f.tierB)
	}
	if len(override.ExcludeTierIDs) != 1 {
		t.Fatalf("tier exclusions = %v, want only the legacy hop's tier", override.ExcludeTierIDs)
	}
}
