package service

// M-1332: card-level 2-failure circuit breaker through the real resolver seam
// (applyTierResolutionWithOverride), DB-backed. Two failures on a tier move
// the run to an alternate healthy tier, and when every tier is excluded the
// resolver refuses to retry the excluded failing tier instead of running a
// 3rd consecutive time.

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

// pinRecordTwoFailures records two failed runs of agent on tier against the
// card, reloading the card between them as the completion path does.
func pinRecordTwoFailures(t *testing.T, s *TaskService, q *db.Queries, issueID pgtype.UUID, agent db.Agent, tier db.ModelTier) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < cardTierFailureThreshold; i++ {
		card, err := q.GetIssue(ctx, issueID)
		if err != nil {
			t.Fatalf("load card: %v", err)
		}
		s.recordCardTierFailure(ctx, card, agent.ID, tier.ID)
	}
}

// Card bound to X (warm tier, cost 10); X fails twice; the cheaper Y (cost 1)
// must win. Before the failures the sticky binding keeps X, so the change is
// caused by the exclusion.
func TestM1292_CardPinMovesBoundTierToAlternate(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	issueID := util.MustParseUUID(w.issue)
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)

	resolve := func() (tierResolution, bool) {
		t.Helper()
		res, _, queued, err := w.s.svc.applyTierResolutionWithOverride(ctx,
			w.eng, issueID, nil, TierTriggerOverride{}, pgtype.UUID{})
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		return res, queued
	}

	base, queued := resolve()
	if queued {
		t.Fatal("baseline resolution queued")
	}
	m958WantTier(t, base, w.warmTier, "sticky binding before failures")

	pinRecordTwoFailures(t, w.s.svc, w.s.qq, issueID, w.eng, w.warmTier)

	res, queued := resolve()
	if queued {
		t.Fatal("pinned resolution queued although an alternate tier exists")
	}
	m958WantTier(t, res, w.cheapTier, "two failures on bound tier X resolve to Y")
}

// Card bound to X, X the only tier for the agent: two failures on X exclude it
// and the M-1332 circuit breaker refuses to resolve a 3rd run onto X.
func TestM1292_CardPinOnlyTierStillResolves(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "pin only rt")
	eng := s.agentWithRole(t, "pin only eng", rt, "engineer")
	only := s.tier(t, "pin-only-x", 0, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, only)
	member := seedTierMember(t, s.qq, util.UUIDToString(only.ID), util.UUIDToString(rt), "pin-only", "m-pin-only", 0, 99)
	eng, err := s.qq.GetAgent(ctx, eng.ID)
	if err != nil {
		t.Fatalf("reload agent: %v", err)
	}
	issue := s.fx.Issue(t, "pin only issue", testutil.Cols{"priority": "low"})
	issueID := util.MustParseUUID(issue)

	if _, err := s.qq.UpsertIssueRoleTierBinding(ctx, db.UpsertIssueRoleTierBindingParams{
		IssueID: issueID, AgentID: eng.ID,
		TierID: only.ID, TierMemberID: member.ID, BoundBy: "auto",
	}); err != nil {
		t.Fatalf("bind: %v", err)
	}
	pinRecordTwoFailures(t, s.svc, s.qq, issueID, eng, only)

	_, _, queued, err := s.svc.applyTierResolutionWithOverride(ctx, eng, issueID, nil, TierTriggerOverride{}, pgtype.UUID{})
	if err == nil && !queued {
		t.Fatal("only-tier card resolved onto excluded failing tier for a 3rd consecutive time")
	}
}

// Wakeups and queued-row restamps call the Role decision point directly, not
// applyTierResolutionWithOverride: the card must be honored there too.
func TestM1292_CardPinHonoredAtRoleDecisionPoint(t *testing.T) {
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rt := s.runtime(t, "pin role rt")
	x := s.tier(t, "pin-role-x", 0, rt, []string{"engineer"}, false, i32(60))
	y := s.tier(t, "pin-role-y", 1, rt, []string{"engineer"}, false, i32(60))
	role := roleForPilot(t, s, "pin role", "engineer")
	issueID := util.MustParseUUID(s.fx.Issue(t, "pin role issue", testutil.Cols{"priority": "low"}))

	resolve := func() tierResolution {
		t.Helper()
		res, _, queued, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID, issueID, nil,
			TierTriggerOverride{Requester: util.MustParseUUID(s.fx.UserID)})
		if err != nil || queued {
			t.Fatalf("resolve: queued=%v err=%v", queued, err)
		}
		return res
	}

	failed, other := x, y
	if util.UUIDToString(resolve().tierID) == util.UUIDToString(y.ID) {
		failed, other = y, x
	}
	pinRecordTwoFailures(t, s.svc, s.qq, issueID, role, failed)
	m958WantTier(t, resolve(), other, "two failures move the Role run to the other tier")

	// Every tier excluded: M-1332 circuit breaker refuses to dispatch onto any
	// excluded failing tier (queuedOnly=true).
	pinRecordTwoFailures(t, s.svc, s.qq, issueID, role, other)
	_, _, queued, err := s.svc.applyRoleTierResolution(ctx, role, role.WorkspaceID, issueID, nil,
		TierTriggerOverride{Requester: util.MustParseUUID(s.fx.UserID)})
	if err != nil {
		t.Fatalf("unexpected error when all tiers excluded: %v", err)
	}
	if !queued {
		t.Fatal("expected queuedOnly=true when all tiers hit the 2-failure circuit breaker")
	}
}

// M-1332: verify one-shot escalation to Claude Arc when a failing tier hits
// threshold and no healthy fallback tier took over.
func TestM1332_CardTierCircuitBreakerEscalatesOnceToClaudeArc(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker esc rt")
	eng := s.agentWithRole(t, "breaker eng", rt, "engineer")
	claudeArc := s.agentWithRole(t, "Claude Arc", rt, "architect")
	tierX := s.tier(t, "breaker-x", 0, rt, []string{"engineer"}, false, i32(60))
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker esc issue", testutil.Cols{"priority": "low"}))

	var dispatched int
	var dispatchedContent string
	s.svc.CommentTriggers = commentTriggerRecorder(func(_ context.Context, _ db.Issue, c db.Comment) {
		dispatched++
		dispatchedContent = c.Content
	})

	load := func() db.Issue {
		t.Helper()
		card, err := s.qq.GetIssue(ctx, issueID)
		if err != nil {
			t.Fatalf("load card: %v", err)
		}
		return card
	}

	// Failure #1: must not escalate yet.
	s.svc.recordCardTierFailure(ctx, load(), eng.ID, tierX.ID)
	if s.svc.maybeEscalateCardTierFailure(ctx, issueID, eng.ID, tierX.ID, "agent_provider_quota_limit") {
		t.Fatal("escalated after only 1 failure")
	}
	if dispatched != 0 {
		t.Fatalf("dispatched %d triggers after 1 failure, want 0", dispatched)
	}

	// Failure #2: escalates once to Claude Arc with failure class.
	s.svc.recordCardTierFailure(ctx, load(), eng.ID, tierX.ID)
	if !s.svc.maybeEscalateCardTierFailure(ctx, issueID, eng.ID, tierX.ID, "agent_provider_quota_limit") {
		t.Fatal("did not escalate after 2 failures")
	}
	if dispatched != 1 {
		t.Fatalf("dispatched %d triggers after 2 failures, want 1", dispatched)
	}
	wantMention := "mention://agent/" + util.UUIDToString(claudeArc.ID)
	if !containsAll(dispatchedContent, wantMention, "agent_provider_quota_limit", "breaker-x") {
		t.Fatalf("escalation comment missing expected details: %q", dispatchedContent)
	}
	if !cardTierEscalated(load(), eng.ID) {
		t.Fatal("escalation marker not persisted on card metadata")
	}

	// Failure #3: idempotent — must not escalate again.
	s.svc.recordCardTierFailure(ctx, load(), eng.ID, tierX.ID)
	if s.svc.maybeEscalateCardTierFailure(ctx, issueID, eng.ID, tierX.ID, "agent_provider_quota_limit") {
		t.Fatal("escalated more than once for the same card/agent")
	}
	if dispatched != 1 {
		t.Fatalf("dispatched %d triggers after 3 failures, want 1", dispatched)
	}

	// Recovery on tierX clears both the failure count and the escalation marker.
	clearCardTierFailuresInTx(ctx, s.qq, db.AgentTaskQueue{
		IssueID: issueID, AgentID: eng.ID, TierID: tierX.ID,
	})
	if cardTierEscalated(load(), eng.ID) {
		t.Fatal("escalation marker not cleared after tier recovery")
	}
}

// M-1332 item 1: FailTask must skip auto-retry (CreateRetryTask) once the
// current failure hits cardTierFailureThreshold, preventing a 3rd run on the
// excluded tier even for a retryable reason like provider_network.
func TestM1332_FailTaskSkipsRetryOnSecondFailure(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker retry rt")
	eng := s.agentWithRole(t, "breaker retry eng", rt, "engineer")
	tierX := s.tier(t, "breaker-retry-x", 0, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, tierX)
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker retry issue", testutil.Cols{
		"priority":      "low",
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(eng.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}

	// Failure #1 (count 0 -> 1): retry should still be allowed.
	task1, err := s.svc.enqueueIssueTaskWithOverride(ctx, issue, pgtype.UUID{}, false, "", util.MustParseUUID(s.fx.UserID), pgtype.UUID{}, pgtype.Timestamptz{}, OriginDerived, false, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("enqueue task1: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, task1.ID); err != nil {
		t.Fatalf("mark task1 running: %v", err)
	}
	if _, err := s.svc.FailTask(ctx, task1.ID, "network timeout", "", "", "", taskfailure.ReasonAgentProviderNetwork.String(), false, "", ""); err != nil {
		t.Fatalf("FailTask 1: %v", err)
	}
	tasksAfter1, err := s.qq.ListTasksByIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("list tasks after fail 1: %v", err)
	}
	if len(tasksAfter1) != 2 {
		t.Fatalf("expected 2 tasks (original + 1 retry) after failure #1, got %d", len(tasksAfter1))
	}

	// Failure #2 on the retry (count 1 -> 2): retry must be skipped so no 3rd
	// run is created on the excluded tier.
	var retryTask db.AgentTaskQueue
	for _, tk := range tasksAfter1 {
		if tk.ID != task1.ID {
			retryTask = tk
		}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, retryTask.ID); err != nil {
		t.Fatalf("mark retry running: %v", err)
	}
	if _, err := s.svc.FailTask(ctx, retryTask.ID, "network timeout", "", "", "", taskfailure.ReasonAgentProviderNetwork.String(), false, "", ""); err != nil {
		t.Fatalf("FailTask 2: %v", err)
	}
	tasksAfter2, err := s.qq.ListTasksByIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("list tasks after fail 2: %v", err)
	}
	if len(tasksAfter2) != 2 {
		t.Fatalf("expected retry to be skipped on 2nd failure (stay at 2 tasks), got %d", len(tasksAfter2))
	}
}

// M-1332 item 2: parkOverrun must not restamp a parked card back onto an
// allow_fallback tier that is excluded by the card's 2-failure circuit breaker.
func TestM1332_ParkOverrunSkipsExcludedFallbackTier(t *testing.T) {
	f := newTierParkFixture(t, false)
	ctx := context.Background()
	f.ageTask(t, DefaultTierParkTimeout+5*time.Minute)
	f.makeBFallback(t)

	tierB, err := f.q.GetModelTierByID(ctx, util.MustParseUUID(f.tierB))
	if err != nil {
		t.Fatalf("load tierB: %v", err)
	}
	pinRecordTwoFailures(t, f.svc, f.q, f.issue.ID, f.agent, tierB)

	if _, stamped := f.svc.parkOverrun(ctx, f.reloadTask(t), f.agent); stamped {
		t.Fatal("parkOverrun restamped onto an excluded failing fallback tier")
	}
	row := f.reloadTask(t)
	if row.Status != "failed" || row.FailureReason.String != taskfailure.ReasonTierExhausted.String() {
		t.Fatalf("parkOverrun row status=%s reason=%s, want failed/%s",
			row.Status, row.FailureReason.String, taskfailure.ReasonTierExhausted.String())
	}
}

// M-1332 item 3: maybeEscalateCardTierFailure must not escalate (or burn the
// one-shot marker) when another healthy non-excluded tier exists for the agent,
// even if that tier is busy.
func TestM1332_NoFalseEscalationWhenHealthyTierExists(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker healthy rt")
	eng := s.agentWithRole(t, "breaker healthy eng", rt, "engineer")
	_ = s.agentWithRole(t, "Claude Arc", rt, "architect")
	tierX := s.tier(t, "breaker-h-x", 0, rt, []string{"engineer"}, false, i32(60))
	tierY := s.tier(t, "breaker-h-y", 1, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, tierX, tierY)
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker healthy issue", testutil.Cols{"priority": "low"}))

	var dispatched int
	s.svc.CommentTriggers = commentTriggerRecorder(func(_ context.Context, _ db.Issue, _ db.Comment) {
		dispatched++
	})

	pinRecordTwoFailures(t, s.svc, s.qq, issueID, eng, tierX)
	if s.svc.maybeEscalateCardTierFailure(ctx, issueID, eng.ID, tierX.ID, "agent_error") {
		t.Fatal("escalated even though healthy fallback tierY exists")
	}
	if dispatched != 0 {
		t.Fatalf("dispatched %d triggers when healthy fallback exists, want 0", dispatched)
	}
	card, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("reload card: %v", err)
	}
	if cardTierEscalated(card, eng.ID) {
		t.Fatal("one-shot escalation marker consumed while healthy fallback tierY exists")
	}
}

// M-1332 item 4: a member's manual rerun clears the card's circuit breaker
// failure counts, timestamps, and one-shot escalation marker.
func TestM1332_ManualRerunClearsCardTierBreaker(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker rerun rt")
	eng := s.agentWithRole(t, "breaker rerun eng", rt, "engineer")
	tierX := s.tier(t, "breaker-rerun-x", 0, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, tierX)
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker rerun issue", testutil.Cols{
		"priority":      "low",
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(eng.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}

	pinRecordTwoFailures(t, s.svc, s.qq, issueID, eng, tierX)
	s.svc.escalateCardTierCircuitBreaker(ctx, issue, eng.ID, tierX.ID, "agent_provider_quota_limit")

	if _, err := s.svc.RerunIssue(ctx, issueID, pgtype.UUID{}, pgtype.UUID{}, util.MustParseUUID(s.fx.UserID), false, nil); err != nil {
		t.Fatalf("RerunIssue: %v", err)
	}
	reloaded, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("reload issue: %v", err)
	}
	if got := cardExcludedTierIDs(reloaded, eng.ID); len(got) != 0 {
		t.Fatalf("manual rerun left excluded tiers: %v", got)
	}
	if cardTierEscalated(reloaded, eng.ID) {
		t.Fatal("manual rerun left escalation marker set")
	}
}

// M-1332 round 2 item 3: when fail #2 trips the breaker on a reason outside
// tierFailoverEligible (e.g., timeout), the breaker trip itself must fail over
// onto a healthy alternate tier instead of stranding the card.
func TestM1332_BreakerTripFailsOverOnTimeout(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker timeout rt")
	eng := s.agentWithRole(t, "breaker timeout eng", rt, "engineer")
	tierX := s.tier(t, "breaker-to-x", 0, rt, []string{"engineer"}, false, i32(60))
	tierY := s.tier(t, "breaker-to-y", 1, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, tierX, tierY)
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker timeout issue", testutil.Cols{
		"priority":      "low",
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(eng.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}

	// Seed 1 prior failure on tierX, then fail a timeout run on tierX.
	s.svc.recordCardTierFailure(ctx, issue, eng.ID, tierX.ID)
	task, err := s.svc.enqueueIssueTaskWithOverride(ctx, issue, pgtype.UUID{}, false, "", util.MustParseUUID(s.fx.UserID), pgtype.UUID{}, pgtype.Timestamptz{}, OriginDerived, false, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("enqueue task: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now(), tier_id = $2 WHERE id = $1`, task.ID, tierX.ID); err != nil {
		t.Fatalf("mark task running on tierX: %v", err)
	}
	if _, err := s.svc.FailTask(ctx, task.ID, "timed out", "", "", "", "timeout", false, "", ""); err != nil {
		t.Fatalf("FailTask timeout: %v", err)
	}
	tasks, err := s.qq.ListTasksByIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("list tasks: %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("expected breaker-trip failover to enqueue a replacement run (2 tasks total), got %d", len(tasks))
	}
	var replacement db.AgentTaskQueue
	for _, tk := range tasks {
		if tk.ID != task.ID {
			replacement = tk
		}
	}
	if util.UUIDToString(replacement.TierID) != util.UUIDToString(tierY.ID) {
		t.Fatalf("failover replacement tier = %s, want healthy alternate tier %s", util.UUIDToString(replacement.TierID), util.UUIDToString(tierY.ID))
	}
}

// M-1332 round 3 item 4: default member assign/reassign path
// (EnqueueTaskForIssueWithHandoff) clears the card's breaker counts and
// escalation marker.
func TestM1332_MemberAssignWithHandoffClearsCardTierBreaker(t *testing.T) {
	s := tier423Fixture(t)
	ctx := context.Background()
	rt := s.runtime(t, "breaker reassign rt")
	eng := s.agentWithRole(t, "breaker reassign eng", rt, "engineer")
	tierX := s.tier(t, "breaker-reassign-x", 0, rt, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, tierX)
	issueID := util.MustParseUUID(s.fx.Issue(t, "breaker reassign issue", testutil.Cols{
		"priority":      "low",
		"assignee_type": "agent",
		"assignee_id":   util.UUIDToString(eng.ID),
	}))
	issue, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("load issue: %v", err)
	}

	pinRecordTwoFailures(t, s.svc, s.qq, issueID, eng, tierX)
	s.svc.escalateCardTierCircuitBreaker(ctx, issue, eng.ID, tierX.ID, "agent_provider_quota_limit")

	if _, err := s.svc.EnqueueTaskForIssueWithHandoff(ctx, issue, "", util.MustParseUUID(s.fx.UserID)); err != nil {
		t.Fatalf("EnqueueTaskForIssueWithHandoff: %v", err)
	}
	reloaded, err := s.qq.GetIssue(ctx, issueID)
	if err != nil {
		t.Fatalf("reload issue: %v", err)
	}
	if got := cardExcludedTierIDs(reloaded, eng.ID); len(got) != 0 {
		t.Fatalf("member assign left excluded tiers: %v", got)
	}
	if cardTierEscalated(reloaded, eng.ID) {
		t.Fatal("member assign left escalation marker set")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
