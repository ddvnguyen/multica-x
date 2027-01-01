package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func delegatedHandbackTaskCount(t *testing.T, f principalFixture, issue pgtype.UUID) int {
	t.Helper()
	return f.Count(t, `SELECT count(*) FROM agent_task_queue
		WHERE issue_id=$1
		  AND context -> 'turn_end_router' ->> 'origin' = 'derived'
		  AND context -> 'turn_end_router' ->> 'reason' = 'delegated_handback'`, issue)
}

func seedDelegatedHandbackRun(t *testing.T, f principalFixture, issue pgtype.UUID, agent, stateHash, age string) string {
	t.Helper()
	id := f.Task(t, agent, testutil.Cols{
		"issue_id":      util.UUIDToString(issue),
		"runtime_id":    testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agent + "')"),
		"status":        "completed",
		"created_at":    testutil.Raw("now() - interval '" + age + "'"),
		"workflow_step": "in_progress",
	})
	if err := f.q.SetTaskTurnEndRouterContext(context.Background(), db.SetTaskTurnEndRouterContextParams{
		ID: parseTestUUID(t, id), Reason: "delegated_handback", Destination: "assignee", StateHash: stateHash,
		BaselineStatus: "in_progress", BaselineCommentCount: 0, BaselineHeadSha: "",
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestDelegatedHandbackQueuesOneAssigneeRun is acceptance (a): a non-assignee
// completed run on an in_progress card with no mention/status/wakeup leaves
// exactly one assignee handback run stamped with reason=delegated_handback.
func TestDelegatedHandbackQueuesOneAssigneeRun(t *testing.T) {
	ctx := context.Background()
	f, svc, issue, assignee := continueFixture(t, "in_progress")
	worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
	task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})

	d := svc.DecideContinueUnfinishedStep(ctx, task)
	if d.Outcome != "queued:delegated_handback" {
		t.Fatalf("delegated handback outcome = %q, want queued:delegated_handback (reminder %q)", d.Outcome, d.Reminder)
	}
	if d.ContinuationID == "" {
		t.Fatal("delegated handback returned no task id")
	}
	if got := continuePendingCount(t, f, issue); got != 1 {
		t.Fatalf("pending tasks = %d, want exactly 1 delegated handback", got)
	}
	handed, err := f.q.GetAgentTask(ctx, parseTestUUID(t, d.ContinuationID))
	if err != nil {
		t.Fatalf("load delegated handback task: %v", err)
	}
	if util.UUIDToString(handed.AgentID) != assignee {
		t.Fatalf("handback agent = %s, want assignee %s", util.UUIDToString(handed.AgentID), assignee)
	}
	if !handed.RerunOfTaskID.Valid || util.UUIDToString(handed.RerunOfTaskID) != util.UUIDToString(task.ID) {
		t.Fatalf("handback rerun_of_task_id = %v, want source %s", handed.RerunOfTaskID, util.UUIDToString(task.ID))
	}
	if handed.WorkflowStep.String != "in_progress" {
		t.Fatalf("handback workflow_step = %q, want in_progress", handed.WorkflowStep.String)
	}
	reason, destination := turnEndRouterTaskRouting(handed)
	if reason != "delegated_handback" || destination != "assignee" {
		t.Fatalf("handback routing = (%q,%q), want (delegated_handback,assignee)", reason, destination)
	}
	if !handed.HandoffNote.Valid || !strings.Contains(handed.HandoffNote.String, "@mention the assignee") {
		t.Fatalf("handback note missing handback rule: %q", handed.HandoffNote.String)
	}
	if got := delegatedHandbackTaskCount(t, f, issue); got != 1 {
		t.Fatalf("delegated handback tasks = %d, want 1", got)
	}

	// Metrics group the handback under its own reason and destination.
	rows, err := f.q.ListTurnEndRouterReasonMetrics(ctx, db.ListTurnEndRouterReasonMetricsParams{
		WorkspaceID: parseTestUUID(t, f.WorkspaceID),
		Since:       pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
	})
	if err != nil {
		t.Fatalf("list turn-end router metrics: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Reason == "delegated_handback" && row.Destination == "assignee" && row.RunCount == 1 {
			found = true
		}
	}
	if !found {
		t.Fatalf("turn-end router metrics missing delegated_handback/assignee row: %+v", rows)
	}
	if !strings.Contains(d.Reminder, "assignee") {
		t.Fatalf("queued reminder = %q, want assignee handback wording", d.Reminder)
	}
}

// TestDelegatedHandbackSecondRunAndPingPongSuppressed is acceptance (b):
// a repeat decision for the same delegated run, a second delegated run on the
// same issue inside the cooldown window, and a rerun chain already carrying
// delegated_handback all suppress a fresh handback.
func TestDelegatedHandbackSecondRunAndPingPongSuppressed(t *testing.T) {
	ctx := context.Background()
	f, svc, issue, _ := continueFixture(t, "in_progress")
	worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
	first := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})

	d := svc.DecideContinueUnfinishedStep(ctx, first)
	if d.Outcome != "queued:delegated_handback" {
		t.Fatalf("first handback outcome = %q", d.Outcome)
	}
	// Complete the handback but keep it within the 15-minute cooldown window.
	f.Exec(t, "UPDATE agent_task_queue SET status='completed',created_at=now()-interval '5 minutes' WHERE id=$1", d.ContinuationID)

	// Same source run decided again: max one automatic handback per delegated run.
	repeat := svc.DecideContinueUnfinishedStep(ctx, first)
	if repeat.Outcome != "suppressed:delegated_handback_duplicate" {
		t.Fatalf("repeat outcome = %q, want suppressed:delegated_handback_duplicate", repeat.Outcome)
	}

	// A different non-assignee run on the same issue inside the cooldown.
	second := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
	cooldown := svc.DecideContinueUnfinishedStep(ctx, second)
	if cooldown.Outcome != "suppressed:delegated_handback_cooldown" {
		t.Fatalf("second run outcome = %q, want suppressed:delegated_handback_cooldown", cooldown.Outcome)
	}
	if got := delegatedHandbackTaskCount(t, f, issue); got != 1 {
		t.Fatalf("delegated handback tasks = %d, want 1", got)
	}

	// Ping-pong: a rerun of a delegated_handback task cannot trigger another.
	f2, svc2, issue2, _ := continueFixture(t, "in_progress")
	worker2 := f2.privateAgentOwnedBy(t, f2.UserID, "handback-worker")
	parent := seedDelegatedHandbackRun(t, f2, issue2, worker2, "chain-parent", "20 minutes")
	child := continueCompletedRun(t, f2, issue2, worker2, "in_progress", pgtype.UUID{}, parseTestUUID(t, parent))
	ping := svc2.DecideContinueUnfinishedStep(ctx, child)
	if ping.Outcome != "suppressed:delegated_handback_hop" {
		t.Fatalf("rerun-chain outcome = %q, want suppressed:delegated_handback_hop", ping.Outcome)
	}
}

// TestDelegatedHandbackSuppressedByAssigneeActiveWork is acceptance (c): an
// assignee with live/queued work on the issue is never handed another run.
func TestDelegatedHandbackSuppressedByAssigneeActiveWork(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{"running", "queued"} {
		t.Run(status, func(t *testing.T) {
			f, svc, issue, assignee := continueFixture(t, "in_progress")
			worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
			f.Task(t, assignee, testutil.Cols{
				"issue_id":   util.UUIDToString(issue),
				"runtime_id": testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + assignee + "')"),
				"status":     status,
			})
			task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})

			d := svc.DecideContinueUnfinishedStep(ctx, task)
			if !strings.HasPrefix(d.Outcome, "suppressed:") {
				t.Fatalf("busy-assignee outcome = %q, want suppressed", d.Outcome)
			}
			if got := delegatedHandbackTaskCount(t, f, issue); got != 0 {
				t.Fatalf("delegated handback tasks = %d, want 0", got)
			}
			if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1
				AND status IN ('queued','deferred','dispatched','running','waiting_local_directory')`, issue); got != 1 {
				t.Fatalf("active tasks = %d, want only the pre-existing assignee run", got)
			}
		})
	}
}

// TestDelegatedHandbackSuppressedByGuardrails is acceptance (d) plus the
// stale/parked/reassigned guardrails: open plan, idle card, closed project,
// reassignment after the run, cooldown, daily cap, and shared derived cap.
func TestDelegatedHandbackSuppressedByGuardrails(t *testing.T) {
	ctx := context.Background()

	t.Run("open plan", func(t *testing.T) {
		f, svc, issue, assignee := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		planID := f.Insert(t, "agent_plan", testutil.Cols{
			"workspace_id":       f.WorkspaceID,
			"issue_id":           util.UUIDToString(issue),
			"task_id":            util.UUIDToString(task.ID),
			"agent_id":           assignee,
			"title":              "open plan",
			"status":             "draft",
			"revision":           1,
			"submitted_revision": 0,
		})
		_ = planID
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:open_ask_plan" {
			t.Fatalf("open-plan outcome = %q, want suppressed:open_ask_plan", d.Outcome)
		}
	})

	t.Run("idle 72h", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		// The card was quiet before the run; the run's own report then bumped
		// updated_at / last_activity_at, as CreateComment does.
		f.Exec(t, "UPDATE issue SET created_at=now()-interval '80 hours',updated_at=now(),last_activity_at=now() WHERE id=$1", util.UUIDToString(issue))
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_idle" {
			t.Fatalf("idle outcome = %q, want suppressed:delegated_handback_idle", d.Outcome)
		}
	})

	t.Run("cancelled project", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		project := f.Insert(t, "project", testutil.Cols{"workspace_id": f.WorkspaceID, "title": "closed", "status": "cancelled"})
		f.Exec(t, "UPDATE issue SET project_id=$1 WHERE id=$2", project, util.UUIDToString(issue))
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_project_closed" {
			t.Fatalf("cancelled-project outcome = %q, want suppressed:delegated_handback_project_closed", d.Outcome)
		}
	})

	t.Run("reassigned after run", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		f.Exec(t, `INSERT INTO activity_log (workspace_id,issue_id,actor_type,actor_id,action,details)
			VALUES ($1,$2,'member',$3,'assignee_changed','{"from":"a","to":"b"}'::jsonb)`,
			f.WorkspaceID, util.UUIDToString(issue), f.UserID)
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_reassigned" {
			t.Fatalf("reassigned outcome = %q, want suppressed:delegated_handback_reassigned", d.Outcome)
		}
	})

	t.Run("derived origin is single hop", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		if err := f.q.SetTaskTurnEndRouterContext(ctx, db.SetTaskTurnEndRouterContextParams{
			ID: task.ID, Reason: "", Destination: "", StateHash: "derived-empty",
			BaselineStatus: "in_progress",
		}); err != nil {
			t.Fatal(err)
		}
		task, err := f.q.GetAgentTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_hop" {
			t.Fatalf("derived-origin outcome = %q, want suppressed:delegated_handback_hop", d.Outcome)
		}
	})

	t.Run("cooldown", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		seedDelegatedHandbackRun(t, f, issue, worker, "cooldown-seed", "5 minutes")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_cooldown" {
			t.Fatalf("cooldown outcome = %q, want suppressed:delegated_handback_cooldown", d.Outcome)
		}
	})

	t.Run("daily cap dedupes note", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		for i := 0; i < delegatedHandbackDailyCap; i++ {
			seedDelegatedHandbackRun(t, f, issue, worker, fmt.Sprintf("cap-seed-%d", i), "20 minutes")
		}
		first := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		if d := svc.DecideContinueUnfinishedStep(ctx, first); d.Outcome != "suppressed:delegated_handback_daily_cap" {
			t.Fatalf("daily-cap outcome = %q, want suppressed:delegated_handback_daily_cap", d.Outcome)
		}
		second := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		if d := svc.DecideContinueUnfinishedStep(ctx, second); d.Outcome != "suppressed:delegated_handback_daily_cap" {
			t.Fatalf("second daily-cap outcome = %q, want suppressed:delegated_handback_daily_cap", d.Outcome)
		}
		if got := f.Count(t, "SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action=$2", issue, delegatedHandbackCappedAction); got != 1 {
			t.Fatalf("capped notes = %d, want 1", got)
		}
	})

	t.Run("shared derived cap", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		for i := 0; i < maxDerivedRunsPerIssue24h; i++ {
			seedTurnEndRouterRun(t, f, issue, worker, "continuation", fmt.Sprintf("shared-seed-%d", i))
		}
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		if d := svc.DecideContinueUnfinishedStep(ctx, task); d.Outcome != "suppressed:delegated_handback_daily_cap" {
			t.Fatalf("shared-derived-cap outcome = %q, want suppressed:delegated_handback_daily_cap", d.Outcome)
		}
	})
}

func TestDelegatedHandbackShadowAndAssigneeAvailability(t *testing.T) {
	ctx := context.Background()

	t.Run("shadow mode records would queue", func(t *testing.T) {
		f, svc, issue, _ := continueFixture(t, "in_progress")
		if _, err := f.q.SetWorkspaceSetting(ctx, db.SetWorkspaceSettingParams{ID: parseTestUUID(t, f.WorkspaceID), Key: "turn_end_router_mode", Value: []byte(`"shadow"`)}); err != nil {
			t.Fatal(err)
		}
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		d := svc.DecideContinueUnfinishedStep(ctx, task)
		if d.Outcome != "shadow:would_queue" {
			t.Fatalf("shadow outcome = %q, want shadow:would_queue", d.Outcome)
		}
		if got := delegatedHandbackTaskCount(t, f, issue); got != 0 {
			t.Fatalf("shadow mode queued %d delegated handbacks, want 0", got)
		}
		if got := f.Count(t, `SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action='turn_end_router_shadow' AND details->>'reason'='delegated_handback' AND details->>'destination'='assignee'`, issue); got != 1 {
			t.Fatalf("shadow decisions with delegated_handback = %d, want 1", got)
		}
	})

	t.Run("assignee in quota cooldown suppresses cleanly", func(t *testing.T) {
		f, svc, issue, assignee := continueFixture(t, "in_progress")
		until := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		ledger := fmt.Sprintf(`{"rows":[{"tier":"tick","state":"cooldown","cooldown_until":"%s","agents":["%s"]}]}`, until, assignee)
		f.Exec(t, `UPDATE issue SET metadata=jsonb_set(metadata,'{quota_ledger}',to_jsonb($1::text))
			WHERE workspace_id=$2 AND number=86`, ledger, f.WorkspaceID)
		worker := f.privateAgentOwnedBy(t, f.UserID, "handback-worker")
		task := continueCompletedRun(t, f, issue, worker, "in_progress", pgtype.UUID{}, pgtype.UUID{})
		d := svc.DecideContinueUnfinishedStep(ctx, task)
		if d.Outcome != "suppressed:delegated_handback_assignee_quota_cooled" {
			t.Fatalf("quota-cooled outcome = %q, want suppressed:delegated_handback_assignee_quota_cooled", d.Outcome)
		}
		if got := delegatedHandbackTaskCount(t, f, issue); got != 0 {
			t.Fatalf("quota-cooled handbacks = %d, want 0", got)
		}
	})
}
