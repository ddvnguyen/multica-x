package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A wakeup targeting an agent inside a quota wall is deferred; once the failed
// row's own reset (anchored to its completion time) has passed, the same rule
// dispatches normally. Regression for PR 588 review defect 1.
func TestIssueWakeupQuotaDeferralAnchoredToFailureTime(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	ctx := context.Background()
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "at", AfterSeconds: 3600, Instruction: "resume work"})

	// Fresh failure inside a 2-hour quota wall.
	failedID := f.Task(t, agent, testutil.Cols{
		"issue_id":       issue,
		"runtime_id":     testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agent + "')"),
		"status":         "failed",
		"failure_reason": "agent_error.provider_quota_limit",
		"error":          "You've hit your 5-hour limit · resets in 2h",
		"completed_at":   testutil.Raw("now()"),
	})
	f.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id=$1", util.UUIDToString(w.ID))
	wakeDispatch(t, s, w)
	if n := wakeRuns(t, f, w.ID); n != 0 {
		t.Fatalf("wakeup started %d runs inside the quota wall", n)
	}
	got, err := f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		t.Fatal(err)
	}
	if !got.NextFireAt.Valid || !strings.Contains(got.LastError.String, "Wakeup deferred") {
		t.Fatalf("deferred wakeup state = %+v", got)
	}
	if !got.NextFireAt.Time.After(time.Now()) {
		t.Fatalf("NextFireAt not pushed into the future: %s", got.NextFireAt.Time)
	}

	// Age the failed row so its stated reset is in the past; the wall is gone
	// even though this remains the agent's newest terminal row.
	f.Exec(t, "UPDATE agent_task_queue SET completed_at = now() - interval '24 hours', error = $2 WHERE id=$1",
		failedID, "You've hit your 5-hour limit · resets in 1h")
	f.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id=$1", util.UUIDToString(w.ID))
	wakeDispatch(t, s, w)
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("wakeup after expired quota wall started %d runs, want 1", n)
	}
}

// A failure-evidence wake firing inside the 120s window beside a recent
// non-wakeup active run for the same (issue, agent) is coalesced (merged)
// into that run instead of starting a second concurrent one. Other wake
// inputs keep their own run and their waiting-run join semantics.
func TestIssueWakeupDedupMergesIntoRecentActiveRun(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	activeID := f.Task(t, agent, testutil.Cols{
		"issue_id":   issue,
		"runtime_id": testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agent + "')"),
	})
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "at", AfterSeconds: 3600, Instruction: "check again"})
	f.Exec(t, `INSERT INTO issue_wakeup_receipt(id,wakeup_id,revision,event_key,event_type,payload)
		VALUES(gen_random_uuid(),$1,$2,'failed-task','task.failed','{"actor_type":"agent","agent_task_id":"00000000-0000-0000-0000-000000000000"}')`,
		util.UUIDToString(w.ID), w.Revision)
	f.Exec(t, "UPDATE issue_wakeup SET next_fire_at = now() - interval '1 second' WHERE id=$1", util.UUIDToString(w.ID))
	wakeDispatch(t, s, w)
	if n := wakeRuns(t, f, w.ID); n != 0 {
		t.Fatalf("duplicate wakeup started %d runs beside recent active run %s", n, activeID)
	}
	if n := f.Count(t, "SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action='wakeup_triggered' AND details->>'outcome'='merged'", issue); n != 1 {
		t.Fatalf("merged wakeup activity rows = %d, want 1", n)
	}
}
