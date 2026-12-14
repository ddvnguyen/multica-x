package service

// M-897 regression tests for the two Architect-flagged tier-engine bugs:
//
//  1. Cross-runtime head-of-line blocking: one agent with an older queued
//     task on a full runtime must still claim its newer task on a free
//     runtime in a single ClaimTasksForRuntimes call.
//  2. Burst over-stamping: back-to-back enqueues must see the queued backlog
//     and spill onto the next free tier instead of piling every task onto
//     the tier that was free when the burst started.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// One agent with an older queued task stamped on a full runtime (rtA, host
// cap 0) and a newer queued task stamped on a free runtime (rtB). A single
// batch claim over both runtimes must dispatch the rtB task; the rtA
// runtime_no_capacity fence is pair-scoped and must not mark the agent tried.
func TestBatchClaim_FullRuntimeDoesNotStarveFreeRuntime(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)

	for _, rt := range []string{f.rtA, f.rtB} {
		if _, err := f.pool.Exec(ctx,
			`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
			util.MustParseUUID(rt)); err != nil {
			t.Fatalf("ready runtime: %v", err)
		}
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent SET max_concurrent_tasks = 5 WHERE id = $1`,
		util.MustParseUUID(f.agentID)); err != nil {
		t.Fatalf("set agent concurrency: %v", err)
	}
	// Fill the host runtime behind the older task: cap 0 so the cap check
	// trips before the SQL claim is even attempted.
	if _, err := f.pool.Exec(ctx,
		`UPDATE agent_runtime SET max_concurrent_tasks = 0 WHERE id = $1`,
		util.MustParseUUID(f.rtA)); err != nil {
		t.Fatalf("fill runtime A: %v", err)
	}

	oldIssue := f.fx.Issue(t, "batch hol old issue")
	_ = f.fx.Task(t, f.agentID, testutil.Cols{
		"runtime_id": f.rtA,
		"issue_id":   oldIssue,
		"tier_id":    f.tierA,
	})
	// Space out created_at so candidate order is deterministic: the rtA
	// task is strictly older, which is what used to starve the agent.
	time.Sleep(2 * time.Millisecond)
	newIssue := f.fx.Issue(t, "batch hol new issue")
	newTask := f.fx.Task(t, f.agentID, testutil.Cols{
		"runtime_id": f.rtB,
		"issue_id":   newIssue,
		"tier_id":    f.tierB,
	})

	claimed, _, err := f.svc.ClaimTasksForRuntimes(ctx,
		[]pgtype.UUID{util.MustParseUUID(f.rtA), util.MustParseUUID(f.rtB)}, 8)
	if err != nil {
		t.Fatalf("ClaimTasksForRuntimes: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed %d tasks, want 1 (the rtB task)", len(claimed))
	}
	if got := util.UUIDToString(claimed[0].ID); got != newTask {
		t.Fatalf("claimed task = %s, want rtB task %s", got, newTask)
	}
}

// Four back-to-back enqueues against a tier whose member has
// provider_slots=2 must stamp the first two on tier 1 and spill the 3rd–4th
// onto tier 2. Active-only capacity counted 0 for every enqueue in the burst
// and stamped all four on tier 1.
func TestEnqueueBurst_SpillsPastFullMember(t *testing.T) {
	ctx := context.Background()
	f := newTierFailoverFixture(t)

	for _, rt := range []string{f.rtA, f.rtB} {
		if _, err := f.pool.Exec(ctx,
			`UPDATE agent_runtime SET status = 'online', last_seen_at = now(), max_concurrent_tasks = NULL WHERE id = $1`,
			util.MustParseUUID(rt)); err != nil {
			t.Fatalf("ready runtime: %v", err)
		}
	}
	memberA := seedTierMember(t, f.q, f.tierA, f.rtA, "opencode", "model-a", 0, 2)
	memberB := seedTierMember(t, f.q, f.tierB, f.rtB, "opencode", "model-b", 0, 2)

	var got []string
	for i := 0; i < 4; i++ {
		issueID := f.fx.Issue(t, "burst spill issue", testutil.Cols{
			"assignee_type": "agent",
			"assignee_id":   f.agentID,
		})
		issueRow, err := f.q.GetIssue(ctx, util.MustParseUUID(issueID))
		if err != nil {
			t.Fatalf("load issue %d: %v", i, err)
		}
		queued, err := f.svc.EnqueueTaskForIssue(ctx, issueRow)
		if err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
		got = append(got, util.UUIDToString(queued.TierMemberID))
	}
	want := []string{
		util.UUIDToString(memberA.ID),
		util.UUIDToString(memberA.ID),
		util.UUIDToString(memberB.ID),
		util.UUIDToString(memberB.ID),
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("enqueue %d member = %s, want %s (full sequence %v)", i, got[i], want[i], got)
		}
	}
}
