package service

// M-1009: ClaimAgentTask must skip an over-capacity head-of-queue row inside
// the candidate selection itself, instead of claiming it, letting the Go
// fence in ClaimTask requeue it, and starving every claimable row behind
// it. The member fence predicate mirrors TierMemberTaskOverCapacity:
// provider_slots, plus resume_concurrency burst slots for a candidate whose
// warm cache window is still open. DB-backed via sharedTestPool; skips when
// DATABASE_URL is unset.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestClaimAgentTask_SkipsOverCapacityHeadForWarmTask(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)
	if err := f.q.DeleteModelTierMembersByTier(ctx, util.MustParseUUID(f.tierA)); err != nil {
		t.Fatalf("clear tier A members: %v", err)
	}
	// One provider slot plus one warm burst slot.
	member := seedTierMember(t, f.q, f.tierA, f.rtA, "m1009", "m1009-model", 0, 1)
	if _, err := f.pool.Exec(ctx,
		`UPDATE model_tier_member SET resume_concurrency = 1 WHERE id = $1`, member.ID); err != nil {
		t.Fatalf("set resume_concurrency: %v", err)
	}
	t.Cleanup(func() {
		_, _ = f.pool.Exec(context.Background(), `DELETE FROM model_tier_member WHERE id = $1`, member.ID)
	})
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET status = 'online', last_seen_at = now() WHERE id = $1`,
		util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("ready runtime A: %v", err)
	}

	insert := func(title, status string, warm bool, warmWaitUntil pgtype.Timestamptz, age time.Duration) pgtype.UUID {
		t.Helper()
		issueID := f.fx.Issue(t, title)
		var id pgtype.UUID
		if err := f.pool.QueryRow(ctx, `
			INSERT INTO agent_task_queue
				(agent_id, runtime_id, tier_id, tier_member_id, issue_id, status, priority, attempt, max_attempts, is_warm_resume, warm_wait_until)
			VALUES ($1, $2, $3, $4, $5, $6, 0, 1, 1, $7, $8)
			RETURNING id`,
			f.agent.ID, member.RuntimeID, member.TierID, member.ID,
			util.MustParseUUID(issueID), status, warm, warmWaitUntil).Scan(&id); err != nil {
			t.Fatalf("insert %s task: %v", title, err)
		}
		t.Cleanup(func() {
			_, _ = f.pool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, id)
		})
		if age > 0 {
			if _, err := f.pool.Exec(ctx, `UPDATE agent_task_queue SET created_at = now() - ($2 * interval '1 second') WHERE id = $1`,
				id, age.Seconds()); err != nil {
				t.Fatalf("backdate %s task: %v", title, err)
			}
		}
		return id
	}

	// The single provider slot is taken by a running task.
	insert("m1009 running", "running", false, pgtype.Timestamptz{}, 0)
	// Older queued fresh row: at provider_slots=1 with 1 active it is over
	// capacity and must not head-of-line block the claim.
	freshID := insert("m1009 fresh queued", "queued", false, pgtype.Timestamptz{}, 2*time.Minute)
	// Newer queued warm row with an open cache window: it may use the
	// resume_concurrency burst slot.
	warmID := insert("m1009 warm queued", "queued", true,
		pgtype.Timestamptz{Time: time.Now().Add(10 * time.Minute), Valid: true}, time.Minute)

	claimed, err := f.q.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
		AgentID:          f.agent.ID,
		RuntimeID:        util.MustParseUUID(f.rtA),
		PrepareLeaseSecs: 60,
	})
	if err != nil {
		t.Fatalf("ClaimAgentTask: %v", err)
	}
	if claimed.ID != warmID {
		t.Fatalf("claimed task = %s, want the warm task %s (fresh head %s is over capacity)",
			util.UUIDToString(claimed.ID), util.UUIDToString(warmID), util.UUIDToString(freshID))
	}

	// The fresh row stays queued behind the now-full member: a second claim
	// finds nothing claimable (running + dispatched warm = 2 active).
	var freshStatus string
	if err := f.pool.QueryRow(ctx, `SELECT status FROM agent_task_queue WHERE id = $1`, freshID).Scan(&freshStatus); err != nil {
		t.Fatalf("read fresh task: %v", err)
	}
	if freshStatus != "queued" {
		t.Fatalf("fresh task status = %s, want queued", freshStatus)
	}
	if _, err := f.q.ClaimAgentTask(ctx, db.ClaimAgentTaskParams{
		AgentID:          f.agent.ID,
		RuntimeID:        util.MustParseUUID(f.rtA),
		PrepareLeaseSecs: 60,
	}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("second claim err = %v, want pgx.ErrNoRows", err)
	}
}
