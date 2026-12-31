package service

// M-1292 review round 2: card-level tier exclusion through the real resolver
// seam (applyTierResolutionWithOverride), DB-backed. The card is bound to a
// tier by the sticky binding; two failures on that tier must move the run to
// another tier, and when the bound tier is the only one, the run must still
// resolve to it instead of queueing forever.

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

// Card bound to X, X the only tier for the agent: two failures on X exclude it,
// no candidate remains, so the exclusion is ignored and the run resolves to X.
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

	res, _, queued, err := s.svc.applyTierResolutionWithOverride(ctx, eng, issueID, nil, TierTriggerOverride{}, pgtype.UUID{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if queued {
		t.Fatal("only-tier card queued forever; exclusion must be ignored when no candidate remains")
	}
	m958WantTier(t, res, only, "only tier still resolves after two failures")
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

	// Every tier excluded: the exclusions are ignored and the run still resolves.
	pinRecordTwoFailures(t, s.svc, s.qq, issueID, role, other)
	resolve()
}
