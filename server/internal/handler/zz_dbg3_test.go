package handler

import (
	"fmt"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func dumpQueued(t *testing.T, issueID, agentID string) {
	t.Helper()
	rows, err := testPool.Query(t.Context(), `SELECT tier_id::text, tier_explicit::text, tier_parked::text, status FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 ORDER BY created_at`, issueID, agentID)
	if err != nil {
		t.Logf("query: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var tier, ex, pk, st string
		if err := rows.Scan(&tier, &ex, &pk, &st); err != nil {
			t.Logf("scan: %v", err)
			return
		}
		fmt.Printf("  TASK tier=%s explicit=%s parked=%s status=%s\n", tier, ex, pk, st)
	}
}

func TestDbgObligationRows2(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("no db")
	}
	fix := setupRoleRun(t, 1, false)
	roleID := fix.roleID
	issueID := fix.issueID
	root := dbfx.Comment(t, issueID, "Earlier discussion")
	content := roleTierMention(t, fix, "") + " plus " + roleTierMention(t, fix, fix.tierA) + " plus " + roleTierMention(t, fix, fix.tierB)
	commentID := dbfx.Comment(t, issueID, content, testutil.Cols{"parent_id": root})

	blockerID := dbfx.Task(t, roleID, testutil.Cols{
		"runtime_id": fix.rtA,
		"issue_id":   issueID,
		"status":     "running",
		"tier_id":    fix.tierA,
	})
	fmt.Printf("posted=%s blocker=%s\n", commentID, blockerID)
	fmt.Println("AFTER_POST:")
	dumpQueued(t, issueID, roleID)

	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, blockerID)
	dbfx.Exec(t, `UPDATE comment_delivery_obligation SET next_attempt_at='-infinity' WHERE comment_id=$1 AND agent_id=$2`, commentID, roleID)
	if err := testHandler.DrainCommentDeliveryObligations(t.Context(), 50); err != nil {
		t.Fatal(err)
	}
	fmt.Println("AFTER_DRAIN:")
	dumpQueued(t, issueID, roleID)
}
