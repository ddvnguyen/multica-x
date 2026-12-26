package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/dispatch"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// qOwnerForAutopilot returns the member who owns the autopilot's workspace
// (the fixture owner), the principal a manual dispatch resolves to.
func qOwnerForAutopilot(ctx context.Context, pool *pgxpool.Pool, autopilotID pgtype.UUID) (pgtype.UUID, error) {
	var owner pgtype.UUID
	err := pool.QueryRow(ctx, `
		SELECT m.user_id
		FROM autopilot a
		JOIN member m ON m.workspace_id = a.workspace_id
		WHERE a.id = $1
		ORDER BY m.role DESC NULLS LAST, m.created_at
		LIMIT 1
	`, autopilotID).Scan(&owner)
	return owner, err
}

// seedAutopilotWithTask creates a run_only autopilot whose assigned agent has
// one task in the given state, and returns the autopilot, its schedule
// trigger and the task. The task is created directly so the test controls
// its status exactly.
func seedAutopilotWithTask(t *testing.T, pool *pgxpool.Pool, taskStatus string) (db.Autopilot, pgtype.UUID, pgtype.UUID) {
	t.Helper()
	ctx := context.Background()
	q := db.New(pool)
	workspaceID, userID, agentID, _ := seedAttributionFixture(t, pool)

	ap, err := q.CreateAutopilot(ctx, db.CreateAutopilotParams{
		WorkspaceID:   util.MustParseUUID(workspaceID),
		Title:         "queued-check autopilot",
		AssigneeType:  "agent",
		AssigneeID:    util.MustParseUUID(agentID),
		Status:        "active",
		ExecutionMode: "run_only",
		CreatedByType: "member",
		CreatedByID:   util.MustParseUUID(userID),
	})
	if err != nil {
		t.Fatalf("create autopilot: %v", err)
	}

	// A real issue so the task is shaped like one an autopilot would enqueue.
	issue, err := q.CreateIssueWithOrigin(ctx, db.CreateIssueWithOriginParams{
		ID:           dbid.NewV7(),
		Number:       1,
		WorkspaceID:  util.MustParseUUID(workspaceID),
		Title:        "queued-check issue",
		Description:  pgtype.Text{},
		Status:       "todo",
		Priority:     "none",
		AssigneeType: pgtype.Text{String: "agent", Valid: true},
		AssigneeID:   util.MustParseUUID(agentID),
		CreatorType:  "member",
		CreatorID:    util.MustParseUUID(userID),
		OriginType:   pgtype.Text{String: "autopilot", Valid: true},
		OriginID:     ap.ID,
	})
	if err != nil {
		t.Fatalf("create issue: %v", err)
	}
	_ = issue

	// A schedule trigger owned by the same member, so the admission gate
	// resolves the automation principal from it.
	trigger, err := q.CreateAutopilotTrigger(ctx, db.CreateAutopilotTriggerParams{
		AutopilotID:     ap.ID,
		Kind:            "schedule",
		Enabled:         true,
		CronExpression:  pgtype.Text{String: "*/15 * * * *", Valid: true},
		Timezone:        pgtype.Text{String: "UTC", Valid: true},
		CreatedByType:   pgtype.Text{String: "member", Valid: true},
		CreatedByID:     util.MustParseUUID(userID),
		PublishedByType: pgtype.Text{String: "member", Valid: true},
		PublishedByID:   util.MustParseUUID(userID),
	})
	if err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	// One autopilot run for this autopilot, so the task's run id has a parent.
	run, err := q.CreateAutopilotRun(ctx, db.CreateAutopilotRunParams{
		AutopilotID: ap.ID,
		Source:      "schedule",
		Status:      "running",
	})
	if err != nil {
		t.Fatalf("create autopilot run: %v", err)
	}

	// One task of this autopilot, in the status the test wants: the create
	// query hardcodes 'queued', so any other status is set in one UPDATE.
	task, err := q.CreateAutopilotTask(ctx, db.CreateAutopilotTaskParams{
		AgentID:             util.MustParseUUID(agentID),
		AutopilotRunID:      run.ID,
		Priority:            3,
		OriginatorUserID:    pgtype.UUID{},
		AccountableUserID:   pgtype.UUID{},
		RuleVersionID:       pgtype.UUID{},
		OriginatorSource:    pgtype.Text{String: "autopilot_run", Valid: true},
		TriggerEvidenceKind: pgtype.Text{String: "autopilot_run", Valid: true},
	})
	if err != nil {
		t.Fatalf("create autopilot task: %v", err)
	}
	if taskStatus != "queued" {
		tag, err := pool.Exec(ctx, `UPDATE agent_task_queue SET status = $2 WHERE id = $1`, task.ID, taskStatus)
		if err != nil {
			t.Fatalf("set task status %q: %v", taskStatus, err)
		}
		if n := tag.RowsAffected(); n != 1 {
			t.Fatalf("update task status affected %d rows, want 1", n)
		}
	}
	return ap, trigger.ID, task.ID
}

// TestScheduledTickQueuedBlocked covers the M-1194 admission behaviour through
// shouldSkipDispatch: a scheduled tick of a run_only autopilot is skipped when
// an earlier run's task is still queued, while a running/finished task and a
// manual or webhook dispatch still proceed.
func TestScheduledTickQueuedBlocked(t *testing.T) {
	pool := newResolveOriginatorPool(t)
	ctx := context.Background()
	svc := &AutopilotService{Queries: db.New(pool)}

	t.Run("queued earlier task blocks the scheduled tick", func(t *testing.T) {
		ap, triggerID, _ := seedAutopilotWithTask(t, pool, "queued")
		reason, code, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "schedule"), ap, pgtype.UUID{}, triggerID)
		if !skip {
			t.Fatalf("scheduled dispatch with a queued task should be skipped, got reason %q", reason)
		}
		if code != dispatch.ReasonAlreadyActive {
			t.Errorf("reason_code = %q, want %q", code, dispatch.ReasonAlreadyActive)
		}
		if !strings.Contains(reason, "queued") {
			t.Errorf("reason = %q, want it to name the queued task", reason)
		}
	})

	t.Run("running task does not block the scheduled tick", func(t *testing.T) {
		ap, triggerID, _ := seedAutopilotWithTask(t, pool, "running")
		if _, _, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "schedule"), ap, pgtype.UUID{}, triggerID); skip {
			t.Fatalf("scheduled dispatch with a running task should proceed")
		}
	})

	t.Run("finished task does not block the scheduled tick", func(t *testing.T) {
		ap, triggerID, _ := seedAutopilotWithTask(t, pool, "completed")
		if _, _, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "schedule"), ap, pgtype.UUID{}, triggerID); skip {
			t.Fatalf("scheduled dispatch with a finished task should proceed")
		}
	})

	t.Run("manual dispatch still dispatches with a queued task", func(t *testing.T) {
		// The fixture owner is the member who created the autopilot and owns
		// its agent, so it is a genuine clicker for the manual path.
		ap, triggerID, _ := seedAutopilotWithTask(t, pool, "queued")
		clicker, err := qOwnerForAutopilot(ctx, pool, ap.ID)
		if err != nil {
			t.Fatalf("resolve clicker: %v", err)
		}
		if _, _, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "manual"), ap, clicker, triggerID); skip {
			t.Fatalf("manual dispatch with a queued task should still proceed")
		}
	})

	t.Run("webhook dispatch still dispatches with a queued task", func(t *testing.T) {
		ap, triggerID, _ := seedAutopilotWithTask(t, pool, "queued")
		if _, _, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "webhook"), ap, pgtype.UUID{}, triggerID); skip {
			t.Fatalf("webhook dispatch with a queued task should still proceed")
		}
	})

	t.Run("queued retry of a failed task still blocks the scheduled tick", func(t *testing.T) {
		// A failed parent task whose retry is still queued is exactly the
		// backlog M-1194 guards against: the tick must not pile up behind it.
		ap, triggerID, taskID := seedAutopilotWithTask(t, pool, "failed")
		if _, err := svc.Queries.CreateRetryTask(ctx, db.CreateRetryTaskParams{
			ID: taskID,
		}); err != nil {
			t.Fatalf("create retry task: %v", err)
		}
		if _, _, skip := svc.shouldSkipDispatch(withAutopilotTickSource(ctx, "schedule"), ap, pgtype.UUID{}, triggerID); !skip {
			t.Fatalf("scheduled dispatch with a queued retry task should be skipped")
		}
	})
}
