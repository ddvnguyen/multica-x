package service

// M-1332: card-level 2-failure circuit breaker through the real resolver seam
// (applyTierResolutionWithOverride), DB-backed. Two failures on a tier move
// the run to an alternate healthy tier, and when every tier is excluded the
// resolver refuses to retry the excluded failing tier instead of running a
// 3rd consecutive time.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
