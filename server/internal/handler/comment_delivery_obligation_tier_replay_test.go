package handler

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestCommentDeliveryObligationReplaysEveryTierOfOneAgent pins the M-359 fix:
// when a comment's durable input routes to several tiers of one agent, draining
// the obligation must enqueue every tier, not only the first trigger.
//
// The regression it catches: the old drainer dispatched the first claimed
// trigger and returned, so the other picks sat idle until an unrelated event
// re-admitted them. A parked tier row is not part of this path — capacity
// parking is promoted by the tier restamp sweep, not by comment replay — so
// the owed input here has no covering queued task.
func TestCommentDeliveryObligationReplaysEveryTierOfOneAgent(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	fix := setupRoleRun(t, 2, false)
	roleID := fix.roleID
	issueID := fix.issueID

	root := dbfx.Comment(t, issueID, "Earlier discussion")
	content := roleTierMention(t, fix, "") + " plus " + roleTierMention(t, fix, fix.tierA) + " plus " + roleTierMention(t, fix, fix.tierB)
	commentID := dbfx.Comment(t, issueID, content, testutil.Cols{"parent_id": root})
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM comment_delivery_obligation WHERE comment_id=$1 AND agent_id=$2`, commentID, roleID)
		_, _ = testPool.Exec(context.Background(), testutil.DeleteTasksWhere(`issue_id=$1`), issueID)
	})

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content, "parent_id": root})
	if len(preview.Agents) != 3 {
		t.Fatalf("preview agents = %d, want 3 (plain + tier A + tier B): %+v", len(preview.Agents), preview.Agents)
	}

	// A durable obligation with no queued task covering the comment is the
	// deferred state whose replay must reach every picked tier.
	if _, err := testHandler.Queries.UpsertCommentDeliveryObligation(t.Context(), commentDeliveryAdmissionForTest(t, db.UpsertCommentDeliveryObligationParams{
		WorkspaceID: parseUUID(testWorkspaceID), CommentID: parseUUID(commentID), AgentID: parseUUID(roleID),
	})); err != nil {
		t.Fatal(err)
	}
	dbfx.Exec(t, `UPDATE comment_delivery_obligation SET next_attempt_at='-infinity' WHERE comment_id=$1 AND agent_id=$2`, commentID, roleID)
	if err := testHandler.DrainCommentDeliveryObligations(t.Context(), 50); err != nil {
		t.Fatal(err)
	}

	rows, err := testPool.Query(context.Background(),
		`SELECT tier_id::text, tier_explicit::text, tier_parked::text FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND status='queued' AND trigger_comment_id=$3 ORDER BY tier_id`,
		issueID, roleID, commentID)
	if err != nil {
		t.Fatalf("read queued tiers: %v", err)
	}
	defer rows.Close()
	stamps := map[string]bool{}
	autoRows := 0
	for rows.Next() {
		var tierID, explicit, parked string
		if err := rows.Scan(&tierID, &explicit, &parked); err != nil {
			t.Fatalf("scan tier stamp: %v", err)
		}
		stamps[tierID+"/"+explicit+"/"+parked] = true
		if explicit == "false" {
			autoRows++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	if len(stamps) != 3 || autoRows != 1 {
		t.Fatalf("drained replay left %d slots (%v), want 3 (plain + tier A + tier B)", len(stamps), stamps)
	}
	if !stamps[fix.tierA+"/true/false"] {
		t.Fatalf("tier A explicit pick was dropped from the replay: %v", stamps)
	}
	if !stamps[fix.tierB+"/true/false"] {
		t.Errorf("tier B explicit pick was dropped from the replay: %v", stamps)
	}
}
