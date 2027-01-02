package handler

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/service"
)

// M-1332: only a member's assign releases the card's circuit breaker. An agent
// handoff carries a human originator and must leave it armed.
func TestM1332_OnlyMemberAssignReleasesCardTierBreaker(t *testing.T) {
	ctx := context.Background()
	f := newTriageRunFixture(t)
	issueID := f.issueFor(t, "", "breaker release")
	key := "tier_failures_" + f.agentID
	dbfx.Exec(t, `UPDATE issue SET assignee_type = 'agent', assignee_id = $2,
		metadata = jsonb_build_object($3::text, 'armed') WHERE id = $1`, issueID, f.agentID, key)

	armed := func(actorType, actorID string) bool {
		t.Helper()
		issue, err := testHandler.Queries.GetIssue(ctx, parseUUID(issueID))
		if err != nil {
			t.Fatal(err)
		}
		testHandler.dispatchIssueRun(ctx, issue, service.IssueRunTrigger{AssigneeType: "agent"},
			actorType, actorID, "", service.TierTriggerOverride{}, parseUUID(testUserID))
		var ok bool
		dbfx.QueryRow(t, `SELECT jsonb_exists(metadata, $2) FROM issue WHERE id = $1`, issueID, key).Scan(&ok)
		return ok
	}

	if !armed("agent", f.agentID) {
		t.Fatal("agent handoff released the circuit breaker")
	}
	if armed("member", testUserID) {
		t.Fatal("member assign left the circuit breaker armed")
	}
}
