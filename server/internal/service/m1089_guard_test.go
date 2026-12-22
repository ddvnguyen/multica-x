package service

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestM1089GuardSkipBlockers(t *testing.T) {
	f, _, issue, _ := wakeFixture(t)
	ctx := context.Background()
	blocker := f.Issue(t, "blocker")
	if err := AddIssueBlocker(ctx, f.q, parseTestUUID(t, f.WorkspaceID), issue, parseTestUUID(t, blocker), "member", parseTestUUID(t, f.UserID)); err != nil {
		t.Fatal(err)
	}
	f.Cleanup(t, "DELETE FROM issue_blocker WHERE issue_id=$1", issue)
	issueID := issue

	// Stage-blocked: default guard refuses.
	if err := guardIssueNotInTriageSkipBlockers(ctx, f.q, issueID, OriginDerived, false); !errors.Is(err, ErrIssueHasBlockers) {
		t.Fatalf("blocked default = %v, want ErrIssueHasBlockers", err)
	}
	// Failover path bypasses the blocker guard.
	if err := guardIssueNotInTriageSkipBlockers(ctx, f.q, issueID, OriginDerived, true); err != nil {
		t.Fatalf("blocked skip = %v, want nil", err)
	}
	// Triage still refuses even with skip.
	f.Exec(t, "UPDATE issue SET triage_state='pending' WHERE id=$1", issueID)
	if err := guardIssueNotInTriageSkipBlockers(ctx, f.q, issueID, OriginDerived, true); !errors.Is(err, ErrIssueInTriage) {
		t.Fatalf("triage skip = %v, want ErrIssueInTriage", err)
	}
	// restore
	f.Exec(t, "UPDATE issue SET triage_state=NULL WHERE id=$1", issueID)
	_ = db.Issue{}
	_ = pgtype.UUID{}
}
