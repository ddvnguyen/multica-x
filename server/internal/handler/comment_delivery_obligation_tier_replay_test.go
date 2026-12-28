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
// trigger and settled the input, so the other picks sat idle until an unrelated
// event re-admitted them.
func TestCommentDeliveryObligationReplaysEveryTierOfOneAgent(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	fix := setupRoleRun(t, 1, false)
	roleID := fix.roleID
	issueID := fix.issueID

	// A running task on tier A occupies its slot, so the explicit pick on that
	// tier is parked and owed by its obligation, while the plain and tier-B
	// picks queue immediately.
	blockerID := dbfx.Task(t, roleID, testutil.Cols{
		"runtime_id": fix.rtA,
		"issue_id":   issueID,
		"status":     "running",
		"tier_id":    fix.tierA,
	})
	root := dbfx.Comment(t, issueID, "Earlier discussion")
	content := roleTierMention(t, fix, "") + " plus " + roleTierMention(t, fix, fix.tierA) + " plus " + roleTierMention(t, fix, fix.tierB)
	commentID := dbfx.Comment(t, issueID, content, testutil.Cols{"parent_id": root})

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content, "parent_id": root})
	if len(preview.Agents) != 3 {
		t.Fatalf("preview agents = %d, want 3 (plain + tier A + tier B): %+v", len(preview.Agents), preview.Agents)
	}

	var posted CommentResponse
	testutil.Call(t, testHandler.CreateComment,
		withURLParam(newRequest("POST", "/api/issues/"+issueID+"/comments", map[string]any{"content": content}), "id", issueID)).Want(201).JSON(&posted)
	// The two free picks are queued now; the parked pick is a separate owed
	// row (queued with tier_parked) that the replay must add.
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 3 {
		t.Fatalf("queued tasks after posting = %d, want 3 (plain + parked tier A + tier B)", got)
	}
	var parked int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND tier_parked AND status='queued'`,
		issueID, roleID).Scan(&parked); err != nil {
		t.Fatalf("read parked pick: %v", err)
	}
	if parked != 1 {
		t.Fatalf("parked picks = %d, want 1 (tier A)", parked)
	}

	// Complete the blocker so the parked pick's obligation becomes due, then
	// drain once.
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now(), delivered_comment_ids=ARRAY[trigger_comment_id] WHERE id=$1`, blockerID)
	dbfx.Exec(t, `UPDATE comment_delivery_obligation SET next_attempt_at='-infinity' WHERE comment_id=$1 AND agent_id=$2`, commentID, roleID)
	if err := testHandler.DrainCommentDeliveryObligations(t.Context(), 50); err != nil {
		t.Fatal(err)
	}

	rows, err := testPool.Query(context.Background(),
		`SELECT tier_id::text, tier_explicit::text, tier_parked::text FROM agent_task_queue WHERE issue_id=$1 AND agent_id=$2 AND status='queued' ORDER BY tier_id`,
		issueID, roleID)
	if err != nil {
		t.Fatalf("read queued tiers: %v", err)
	}
	stamps := map[string]string{}
	for rows.Next() {
		var tierID, explicit, parked string
		if err := rows.Scan(&tierID, &explicit, &parked); err != nil {
			rows.Close()
			t.Fatalf("scan tier stamp: %v", err)
		}
		stamps[tierID+"/"+explicit+"/"+parked] = "1"
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()

	// The replay must add the parked pick's tier on top of the two that were
	// already queued, and drained slots are no longer parked.
	if len(stamps) != 3 {
		t.Fatalf("drained replay left %d slots (%v), want 3 (plain, tier A, tier B)", len(stamps), stamps)
	}
	if _, ok := stamps[fix.tierA+"/true/false"]; !ok {
		t.Fatalf("tier A was not drained with its explicit pick: %v (a pick was dropped)", stamps)
	}
	if _, ok := stamps[fix.tierB+"/true/false"]; !ok {
		t.Errorf("tier B missing from the drained replay: %v", stamps)
	}
	if _, ok := stamps[fix.tierB+"/false/false"]; !ok {
		t.Errorf("plain pick missing from the drained replay: %v", stamps)
	}

	// The obligation itself must be settled: no input is owed twice.
	if _, err := testHandler.Queries.GetCommentDeliveryObligation(t.Context(), db.GetCommentDeliveryObligationParams{
		WorkspaceID: parseUUID(testWorkspaceID),
		CommentID:   parseUUID(commentID),
		AgentID:     parseUUID(roleID),
	}); err == nil {
		t.Errorf("durable input still owed after a successful drain")
	}
}
