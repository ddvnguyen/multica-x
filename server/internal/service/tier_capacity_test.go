package service

// M-887: tier capacity honours two independent caps, provider_slots is counted
// per tier member, and a wasted silent stop (idle_watchdog with no tool call
// and no output) cools the member and fails over.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestTierMemberFreeSlots(t *testing.T) {
	cap := func(v int32) pgtype.Int4 { return pgtype.Int4{Int32: v, Valid: true} }
	cases := []struct {
		name                          string
		slots, resumeConcurrency      int32
		memberRunning, runtimeRunning int64
		runtimeCap                    pgtype.Int4
		want                          int64
	}{
		{
			name:             "member quota only",
			slots:            3, resumeConcurrency: 0, memberRunning: 1, want: 2,
		},
		{
			name:             "runtime cap is tighter than the member quota",
			slots:            3, resumeConcurrency: 0, memberRunning: 1, runtimeRunning: 4, runtimeCap: cap(5), want: 1,
		},
		{
			name:             "member quota is tighter than the runtime cap",
			slots:            3, resumeConcurrency: 0, memberRunning: 2, runtimeRunning: 1, runtimeCap: cap(9), want: 1,
		},
		{
			name:             "runtime already at cap",
			slots:            99, resumeConcurrency: 0, runtimeRunning: 3, runtimeCap: cap(3), want: 0,
		},
		{
			name:             "runtime over cap is negative, never free",
			slots:            99, resumeConcurrency: 0, runtimeRunning: 5, runtimeCap: cap(3), want: -2,
		},
		{
			name:             "a zero slot quota floors at one",
			slots:            0, resumeConcurrency: 0, want: 1,
		},
		{
			name:             "resume_concurrency adds burst slots",
			slots:            2, resumeConcurrency: 1, memberRunning: 2, want: 1,
		},
		{
			name:             "resume_concurrency still respects runtime cap",
			slots:            2, resumeConcurrency: 2, memberRunning: 1, runtimeRunning: 3, runtimeCap: cap(4), want: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TierMemberFreeSlots(tc.slots, tc.resumeConcurrency, tc.memberRunning, tc.runtimeRunning, tc.runtimeCap); got != tc.want {
				t.Fatalf("free = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestResolveAgentTier_SkipsRuntimeAtCap pins the first acceptance case: a
// tier whose runtime is at max_concurrent_tasks is no free slot, so the next
// tier is picked.
func TestResolveAgentTier_SkipsRuntimeAtCap(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, agent, rtA, rtB, _, tierB := tierTestSetup(t, 99)
	svc := newTierTestService(pool, qq)

	if _, err := pool.Exec(ctx, `UPDATE agent_runtime SET max_concurrent_tasks = 1 WHERE id = $1`, util.MustParseUUID(rtA)); err != nil {
		t.Fatalf("set runtime cap: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `UPDATE agent_runtime SET max_concurrent_tasks = NULL WHERE id = $1`, util.MustParseUUID(rtA))
	})
	// A run on tier A's runtime with no tier stamp: it occupies the host cap
	// but no tier quota, which is exactly the case the resolver used to miss.
	var blocker pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, status, priority) VALUES ($1, $2, 'running', 1) RETURNING id`, agent.ID, util.MustParseUUID(rtA)).Scan(&blocker); err != nil {
		t.Fatalf("insert blocker: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), blocker) })

	res, err := svc.resolveAgentTier(ctx, agent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := util.UUIDToString(res.runtimeID); got != rtB {
		t.Errorf("runtime = %s, want tier-B runtime %s (tier A at cap)", got, rtB)
	}
	if got := util.UUIDToString(res.tierID); got != tierB {
		t.Errorf("tier = %s, want %s", got, tierB)
	}
}

// TestResolveAgentTier_TiersOnOneRuntimeDoNotStarve pins the second acceptance
// case: two tiers on one runtime, only one busy. The other tier keeps its own
// quota instead of inheriting the busy tier's active-run count.
func TestResolveAgentTier_TiersOnOneRuntimeDoNotStarve(t *testing.T) {
	ctx := context.Background()
	pool := sharedTestPool(t)
	qq, agent, rtA, _, tierA, tierB := tierTestSetup(t, 1)
	svc := newTierTestService(pool, qq)

	selections, err := qq.ListAgentTiers(ctx, agent.ID)
	if err != nil {
		t.Fatalf("list tiers: %v", err)
	}
	var tierBRow db.ModelTier
	for _, sel := range selections {
		if util.UUIDToString(sel.ID) == tierB {
			tierBRow = sel
		}
	}
	if !tierBRow.ID.Valid {
		t.Fatal("tier B not selected")
	}
	// Both tiers now run on rtA; tier B keeps 99 slots.
	if _, err := qq.UpdateModelTier(ctx, db.UpdateModelTierParams{
		ID: tierBRow.ID, Name: tierBRow.Name, Idx: tierBRow.Idx,
		RuntimeID: util.MustParseUUID(rtA),
		Provider:  tierBRow.Provider, Model: tierBRow.Model,
		ThinkingLevel: tierBRow.ThinkingLevel, ServiceTier: tierBRow.ServiceTier,
		Cost: tierBRow.Cost, Quality: tierBRow.Quality,
		ProviderSlots: 99, Enabled: true,
	}); err != nil {
		t.Fatalf("move tier B onto rtA: %v", err)
	}

	// Occupy tier A's single slot on the shared runtime.
	var blocker pgtype.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, runtime_id, tier_id, status, priority) VALUES ($1, $2, $3, 'running', 1) RETURNING id`, agent.ID, util.MustParseUUID(rtA), util.MustParseUUID(tierA)).Scan(&blocker); err != nil {
		t.Fatalf("insert blocker: %v", err)
	}
	t.Cleanup(func() { _, _ = qq.CancelAgentTask(context.Background(), blocker) })

	res, err := svc.resolveAgentTier(ctx, agent)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got := util.UUIDToString(res.tierID); got != tierB {
		t.Fatalf("tier = %s, want tier B %s while tier A is busy", got, tierB)
	}
	if got := util.UUIDToString(res.runtimeID); got != rtA {
		t.Fatalf("runtime = %s, want the shared runtime %s", got, rtA)
	}
}

// tierMemberFailoverFixture is newTierFailoverFixture with one seeded member
// per tier, so enqueued runs carry provider_slots stamps (M-887).
func tierMemberFailoverFixture(t *testing.T) (*tierFailoverFixture, db.ModelTierMember, db.ModelTierMember) {
	t.Helper()
	f := newTierFailoverFixture(t)
	ctx := context.Background()
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierB)); err != nil {
		t.Fatalf("clear tier B members: %v", err)
	}
	memberA := seedTierMember(t, f.q, f.tierA, f.rtA, "codebuddy", "model-a", 0, 99)
	memberB := seedTierMember(t, f.q, f.tierB, f.rtB, "codebuddy", "model-b", 0, 99)
	return f, memberA, memberB
}

func memberCooldown(t *testing.T, f *tierFailoverFixture, id pgtype.UUID) (pgtype.Timestamptz, int32) {
	t.Helper()
	var until pgtype.Timestamptz
	var strikes int32
	if err := f.pool.QueryRow(context.Background(),
		`SELECT cooldown_until, idle_watchdog_strikes FROM model_tier_member WHERE id = $1`, id).
		Scan(&until, &strikes); err != nil {
		t.Fatalf("read member cooldown: %v", err)
	}
	return until, strikes
}

func insertRunningMemberTask(t *testing.T, f *tierFailoverFixture, member db.ModelTierMember) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if err := f.pool.QueryRow(context.Background(), `
		INSERT INTO agent_task_queue
			(agent_id, runtime_id, tier_id, tier_member_id, issue_id, status, priority, attempt, max_attempts, started_at)
		VALUES ($1, $2, $3, $4, $5, 'running', 0, 1, 1, now())
		RETURNING id`,
		f.agent.ID, member.RuntimeID, member.TierID, member.ID, util.MustParseUUID(f.issueID)).Scan(&id); err != nil {
		t.Fatalf("insert member task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id)
	})
	return id
}

// TestTierFailover_IdleWatchdogWastedRunCoolsMemberAndFailsOver pins the third
// acceptance case: a watchdog stop with zero tool calls and zero output is a
// provider refusal, so the member cools (30m base, strikes counted) and the
// next tier runs.
func TestTierFailover_IdleWatchdogWastedRunCoolsMemberAndFailsOver(t *testing.T) {
	ctx := context.Background()
	f, memberA, memberB := tierMemberFailoverFixture(t)

	first, err := f.svc.EnqueueTaskForIssue(ctx, f.issue)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if got := util.UUIDToString(first.TierMemberID); got != util.UUIDToString(memberA.ID) {
		t.Fatalf("precondition: first run member = %s, want %s", got, util.UUIDToString(memberA.ID))
	}
	f.runTask(t, first.ID)
	before := time.Now()
	if _, _, err := f.svc.FailTaskWithReport(ctx, first.ID, protocol.TaskFailRequest{
		Error:              "run produced no output before the idle watchdog stopped it",
		FailureReason:      taskfailure.ReasonIdleWatchdog.String(),
		NoToolCallsStarted: true,
		OutputBytes:        0,
	}); err != nil {
		t.Fatalf("FailTaskWithReport: %v", err)
	}

	// The wasted member is cooling for the base window, not the provider flat
	// default, and its strike is recorded for the doubling path.
	until, strikes := memberCooldown(t, f, memberA.ID)
	if !until.Valid {
		t.Fatal("member cooldown was not armed")
	}
	if strikes != 1 {
		t.Fatalf("idle_watchdog_strikes = %d, want 1", strikes)
	}
	window := until.Time.Sub(before)
	if window < DefaultTierIdleWatchdogCooldown-2*time.Minute || window > DefaultTierIdleWatchdogCooldown+2*time.Minute {
		t.Fatalf("member cooldown window = %s, want ~%s", window, DefaultTierIdleWatchdogCooldown)
	}
	if _, tierStrikes := memberCooldown(t, f, memberB.ID); tierStrikes != 0 {
		t.Fatalf("uninvolved member strikes = %d, want 0", tierStrikes)
	}

	// Exactly one replacement, on the other tier/member.
	queued := f.queuedTasks(t)
	if len(queued) != 1 {
		t.Fatalf("runnable runs after failover = %d, want exactly 1", len(queued))
	}
	replacement := queued[0]
	if got := util.UUIDToString(replacement.TierID); got != f.tierB {
		t.Fatalf("replacement tier = %s, want %s", got, f.tierB)
	}
	if got := util.UUIDToString(replacement.TierMemberID); got != util.UUIDToString(memberB.ID) {
		t.Fatalf("replacement member = %s, want %s", got, util.UUIDToString(memberB.ID))
	}

	// A second wasted stop on the same member doubles the window (1h).
	secondID := insertRunningMemberTask(t, f, memberA)
	before = time.Now()
	if _, _, err := f.svc.FailTaskWithReport(ctx, secondID, protocol.TaskFailRequest{
		Error:              "still silent",
		FailureReason:      taskfailure.ReasonIdleWatchdog.String(),
		NoToolCallsStarted: true,
		OutputBytes:        0,
	}); err != nil {
		t.Fatalf("second FailTaskWithReport: %v", err)
	}
	until, strikes = memberCooldown(t, f, memberA.ID)
	if strikes != 2 {
		t.Fatalf("idle_watchdog_strikes = %d, want 2", strikes)
	}
	window = until.Time.Sub(before)
	if window < time.Hour-2*time.Minute || window > time.Hour+2*time.Minute {
		t.Fatalf("second cooldown window = %s, want ~1h", window)
	}
}

// TestTierFailover_IdleWatchdogAfterOutputDoesNotCool pins the boundary: a
// watchdog stop after real output is a hang, not a provider refusal, so no
// cooldown is armed and no replacement run is created.
func TestTierFailover_IdleWatchdogAfterOutputDoesNotCool(t *testing.T) {
	ctx := context.Background()
	f, _, memberB := tierMemberFailoverFixture(t)

	taskID := insertRunningMemberTask(t, f, memberB)
	if _, _, err := f.svc.FailTaskWithReport(ctx, taskID, protocol.TaskFailRequest{
		Error:              "run hung after producing output",
		FailureReason:      taskfailure.ReasonIdleWatchdog.String(),
		NoToolCallsStarted: true,
		OutputBytes:        4096,
	}); err != nil {
		t.Fatalf("FailTaskWithReport: %v", err)
	}
	if until, strikes := memberCooldown(t, f, memberB.ID); until.Valid || strikes != 0 {
		t.Fatalf("cooldown = %v strikes = %d, want none", until.Time, strikes)
	}
	if queued := f.queuedTasks(t); len(queued) != 0 {
		t.Fatalf("hang after output produced %d replacement run(s), want none", len(queued))
	}
}

// TestTierFailover_ISOResetSetsCooldownUntil pins the fourth acceptance case:
// the Codebuddy ISO form lands cooldown_until on the stated instant.
func TestTierFailover_ISOResetSetsCooldownUntil(t *testing.T) {
	ctx := context.Background()
	f, memberA, _ := tierMemberFailoverFixture(t)

	resetAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	msg := "429 Too Many Requests: usage limit reached, reset at " +
		resetAt.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05") + " UTC+8"

	taskID := insertRunningMemberTask(t, f, memberA)
	if _, _, err := f.svc.FailTaskWithReport(ctx, taskID, protocol.TaskFailRequest{
		Error:         msg,
		FailureReason: taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(),
	}); err != nil {
		t.Fatalf("FailTaskWithReport: %v", err)
	}

	until, _ := memberCooldown(t, f, memberA.ID)
	if !until.Valid {
		t.Fatal("member cooldown was not armed")
	}
	if delta := until.Time.Sub(resetAt); delta < -2*time.Second || delta > 2*time.Second {
		t.Fatalf("cooldown_until = %s, want the stated reset %s (delta %s)", until.Time.UTC(), resetAt, delta)
	}
}

// TestTierIdleWatchdogCooldownDoubling pins the escalation shape: 30m, then a
// doubling window capped at 6h, with an env override honoured for the base.
func TestTierIdleWatchdogCooldownDoubling(t *testing.T) {
	saved := tierIdleWatchdogCooldownBase
	tierIdleWatchdogCooldownBase = DefaultTierIdleWatchdogCooldown
	t.Cleanup(func() { tierIdleWatchdogCooldownBase = saved })

	want := []time.Duration{
		30 * time.Minute,
		time.Hour,
		2 * time.Hour,
		4 * time.Hour,
		6 * time.Hour, // 8h clamped
		6 * time.Hour,
	}
	for i, w := range want {
		if got := tierIdleWatchdogCooldown(int32(i + 1)); got != w {
			t.Errorf("strikes %d = %s, want %s", i+1, got, w)
		}
	}
}

// TestClaimTask_MemberSlotsIsolatedOnSharedRuntime pins the claim-time fix:
// two active runs on member A (go-beam, provider_slots=2) on a shared runtime
// must NOT block claiming a queued task for member B (zen-tier, provider_slots=2)
// on that same runtime, while a queued task for member A IS requeued by
// TierMemberTaskOverCapacity.
func TestClaimTask_MemberSlotsIsolatedOnSharedRuntime(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)

	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierB)); err != nil {
		t.Fatalf("clear tier B members: %v", err)
	}
	// Both members share f.rtA, each with provider_slots = 2.
	memberA := seedTierMember(t, f.q, f.tierA, f.rtA, "opencode", "go-beam", 0, 2)
	memberB := seedTierMember(t, f.q, f.tierB, f.rtA, "opencode", "zen-deepseek-free", 0, 2)

	// Ensure the shared runtime is online/fresh with no host cap blocking the 3rd run,
	// and the agent's own concurrency cap is high enough to allow claiming.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
		util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("ready runtime: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent SET max_concurrent_tasks = 10 WHERE id = $1`,
		f.agent.ID); err != nil {
		t.Fatalf("set agent concurrency: %v", err)
	}

	// Occupy both of member A's slots on separate issues (per-(issue, agent) serialization).
	for i := 0; i < 2; i++ {
		issueID := f.fx.Issue(t, "member-a busy issue")
		var activeID pgtype.UUID
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO agent_task_queue
				(agent_id, runtime_id, tier_id, tier_member_id, issue_id, status, priority, attempt, max_attempts, started_at)
			VALUES ($1, $2, $3, $4, $5, 'running', 0, 1, 1, now())
			RETURNING id`,
			f.agent.ID, memberA.RuntimeID, memberA.TierID, memberA.ID, util.MustParseUUID(issueID)).Scan(&activeID); err != nil {
			t.Fatalf("insert active member A task %d: %v", i, err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, activeID)
		})
	}

	// Enqueue via resolver on a fresh issue: resolver skips full memberA and picks memberB.
	issueB := f.fx.Issue(t, "zen-tier claim issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   f.agentID,
	})
	issueBRow, err := f.q.GetIssue(ctx, util.MustParseUUID(issueB))
	if err != nil {
		t.Fatalf("load issue B: %v", err)
	}
	queuedB, err := f.svc.EnqueueTaskForIssue(ctx, issueBRow)
	if err != nil {
		t.Fatalf("EnqueueTaskForIssue: %v", err)
	}
	if got := util.UUIDToString(queuedB.TierMemberID); got != util.UUIDToString(memberB.ID) {
		t.Fatalf("enqueued member = %s, want memberB %s", got, util.UUIDToString(memberB.ID))
	}

	// Claiming on the shared runtime must dispatch queuedB (not requeue it on memberA's count).
	claimed, err := f.svc.ClaimTaskForRuntime(ctx, util.MustParseUUID(f.rtA))
	if err != nil {
		t.Fatalf("ClaimTaskForRuntime: %v", err)
	}
	if claimed == nil {
		t.Fatal("ClaimTaskForRuntime returned nil; memberB task was wrongly blocked by memberA runs")
	}
	if claimed.ID != queuedB.ID {
		t.Fatalf("claimed task = %s, want %s", util.UUIDToString(claimed.ID), util.UUIDToString(queuedB.ID))
	}
	if claimed.Status != "dispatched" {
		t.Fatalf("claimed status = %s, want dispatched", claimed.Status)
	}

	// Meanwhile, a queued task stamped on memberA MUST be over capacity and requeued.
	issueOver := f.fx.Issue(t, "member-a over-capacity issue")
	var queuedOverID pgtype.UUID
	if err := f.pool.QueryRow(ctx, `
		INSERT INTO agent_task_queue
			(agent_id, runtime_id, tier_id, tier_member_id, issue_id, status, priority, attempt, max_attempts)
		VALUES ($1, $2, $3, $4, $5, 'queued', 0, 1, 1)
		RETURNING id`,
		f.agent.ID, memberA.RuntimeID, memberA.TierID, memberA.ID, util.MustParseUUID(issueOver)).Scan(&queuedOverID); err != nil {
		t.Fatalf("insert queued member A task: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, queuedOverID)
	})

	overClaimed, err := f.svc.ClaimTaskForRuntime(ctx, util.MustParseUUID(f.rtA))
	if err != nil {
		t.Fatalf("ClaimTaskForRuntime (member A over capacity): %v", err)
	}
	if overClaimed != nil {
		t.Fatalf("ClaimTaskForRuntime claimed %s for full memberA, want nil (requeued)", util.UUIDToString(overClaimed.ID))
	}
	var statusAfter string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, queuedOverID).Scan(&statusAfter); err != nil {
		t.Fatalf("read memberA queued task status: %v", err)
	}
	if statusAfter != "queued" {
		t.Fatalf("memberA task status after over-capacity claim = %s, want queued", statusAfter)
	}
}
