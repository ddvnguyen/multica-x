package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func idleWatchdogTestIssue(t *testing.T, md map[string]any) db.Issue {
	t.Helper()
	var raw []byte
	if md != nil {
		var err error
		raw, err = json.Marshal(md)
		if err != nil {
			t.Fatalf("marshal metadata: %v", err)
		}
	}
	return db.Issue{
		ID:          pgtype.UUID{Bytes: [16]byte{1, 2, 3, 4}, Valid: true},
		WorkspaceID: pgtype.UUID{Bytes: [16]byte{5, 6, 7, 8}, Valid: true},
		Metadata:    raw,
	}
}

func TestCardIdleWatchdogDecision_BackoffAndCap(t *testing.T) {
	now := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
	agentA := pgtype.UUID{Bytes: [16]byte{0xaa}, Valid: true}
	agentB := pgtype.UUID{Bytes: [16]byte{0xbb}, Valid: true}

	t.Run("no history allows immediate enqueue", func(t *testing.T) {
		issue := idleWatchdogTestIssue(t, nil)
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.IsZero() || strikes != 0 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want zero/false/0", deferTo, block, strikes)
		}
	})

	t.Run("strike 1 active defers instead of immediate retry", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.Equal(until) || strikes != 1 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want %v/false/1", deferTo, block, strikes, until)
		}
		// Other agent on the same card is unaffected.
		otherDefer, otherBlock, otherStrikes := cardIdleWatchdogDecision(issue, agentB, now)
		if otherBlock || !otherDefer.IsZero() || otherStrikes != 0 {
			t.Fatalf("other agent affected: deferTo=%v block=%v strikes=%d", otherDefer, otherBlock, otherStrikes)
		}
	})

	t.Run("strike 2 active blocks automatic re-enqueue", func(t *testing.T) {
		until := now.Add(time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if !block || !deferTo.Equal(until) || strikes != 2 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want %v/true/2", deferTo, block, strikes, until)
		}
	})

	t.Run("expired backoff releases retry while keeping strike count", func(t *testing.T) {
		past := now.Add(-time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): past.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.IsZero() || strikes != 2 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want zero/false/2", deferTo, block, strikes)
		}
	})
}

func TestApplyCardIdleWatchdogBackoffMMX(t *testing.T) {
	now := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
	agentA := pgtype.UUID{Bytes: [16]byte{0xcc}, Valid: true}

	t.Run("strike 1 sets fireAt when unset", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !fireAt.Valid || !fireAt.Time.Equal(until) {
			t.Fatalf("fireAt = %v (valid=%v), want %v", fireAt.Time, fireAt.Valid, until)
		}
	})

	t.Run("strike 1 keeps an even later fireAt", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		later := now.Add(2 * time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		fireAt := pgtype.Timestamptz{Time: later, Valid: true}
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !fireAt.Valid || !fireAt.Time.Equal(later) {
			t.Fatalf("fireAt = %v, want preserved %v", fireAt.Time, later)
		}
	})

	t.Run("strike 2 returns ErrIdleWatchdogCircuitBreaker", func(t *testing.T) {
		until := now.Add(time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now)
		if !errors.Is(err, ErrIdleWatchdogCircuitBreaker) {
			t.Fatalf("err = %v, want ErrIdleWatchdogCircuitBreaker", err)
		}
		if fireAt.Valid {
			t.Fatalf("fireAt should stay unset when blocked, got %v", fireAt.Time)
		}
	})

	t.Run("two-strike threshold stops immediate 6x retry storm", func(t *testing.T) {
		// Simulate consecutive zero-output stops at 2m45s cadence:
		// 1st stop arms 30m backoff; 2nd stop arms 1h backoff and trips the cap.
		saved := tierIdleWatchdogCooldownBase
		tierIdleWatchdogCooldownBase = DefaultTierIdleWatchdogCooldown
		t.Cleanup(func() { tierIdleWatchdogCooldownBase = saved })

		firstBackoff := tierIdleWatchdogCooldown(1)
		secondBackoff := tierIdleWatchdogCooldown(2)
		if firstBackoff < 30*time.Minute {
			t.Fatalf("strike 1 backoff = %s, want >= 30m", firstBackoff)
		}
		if secondBackoff != 2*firstBackoff {
			t.Fatalf("strike 2 backoff = %s, want 2x strike 1 (%s)", secondBackoff, 2*firstBackoff)
		}
		if cardIdleWatchdogThreshold != 2 {
			t.Fatalf("cardIdleWatchdogThreshold = %d, want 2", cardIdleWatchdogThreshold)
		}
	})
}

func TestEnqueueDeferralsMMX_HumanBypassAndQuotaWallMax(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	agentA := pgtype.UUID{Bytes: [16]byte{0xdd}, Valid: true}

	t.Run("human action bypasses strike 2 breaker on issue enqueue", func(t *testing.T) {
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): now.Add(time.Hour).Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		var params db.CreateAgentTaskParams
		if err := applyIssueEnqueueDeferralsMMX(issue, agentA, true, &fireAt, quotaDeferral{}, &params); err != nil {
			t.Fatalf("human action must bypass breaker, got err=%v", err)
		}
		if fireAt.Valid {
			t.Fatalf("human action must not be deferred, got fireAt=%v", fireAt.Time)
		}
	})

	t.Run("human action bypasses strike 2 breaker on mention enqueue", func(t *testing.T) {
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): now.Add(time.Hour).Format(time.RFC3339),
		})
		var params db.CreateAgentTaskParams
		if err := applyMentionEnqueueDeferralsMMX(issue, agentA, true, false, quotaDeferral{}, &params); err != nil {
			t.Fatalf("human mention must bypass breaker, got err=%v", err)
		}
		if params.FireAt.Valid {
			t.Fatalf("human mention must not be deferred, got fireAt=%v", params.FireAt.Time)
		}
	})

	t.Run("issue enqueue keeps later quota-wall fireAt over backoff", func(t *testing.T) {
		backoff := now.Add(30 * time.Minute)
		quotaLater := now.Add(2 * time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): backoff.Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		var params db.CreateAgentTaskParams
		qd := quotaDeferral{fireAt: pgtype.Timestamptz{Time: quotaLater, Valid: true}, resumeAt: quotaLater, accountKey: "acct"}
		if err := applyIssueEnqueueDeferralsMMX(issue, agentA, false, &fireAt, qd, &params); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !fireAt.Valid || !fireAt.Time.Equal(quotaLater) {
			t.Fatalf("fireAt = %v (valid=%v), want later quota wall %v", fireAt.Time, fireAt.Valid, quotaLater)
		}
	})

	t.Run("mention enqueue keeps later of backoff and quota-wall fireAt", func(t *testing.T) {
		backoffLater := now.Add(30 * time.Minute)
		quotaEarlier := now.Add(10 * time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): backoffLater.Format(time.RFC3339),
		})
		var params db.CreateAgentTaskParams
		qd := quotaDeferral{fireAt: pgtype.Timestamptz{Time: quotaEarlier, Valid: true}, resumeAt: quotaEarlier, accountKey: "acct"}
		if err := applyMentionEnqueueDeferralsMMX(issue, agentA, false, false, qd, &params); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !params.FireAt.Valid || !params.FireAt.Time.Equal(backoffLater) {
			t.Fatalf("params.FireAt = %v (valid=%v), want later backoff %v", params.FireAt.Time, params.FireAt.Valid, backoffLater)
		}
	})
}

func TestIdleWatchdogBreakerStopsRouterStormAndAllowsHuman(t *testing.T) {
	ctx := context.Background()
	f, svc, issueID, agentID := continueFixture(t, "in_progress")

	// Rename the fixture agent to Orchestrator (non-tiered) so the router's
	// run_failed -> routeOrchestratorInTx path selects it.
	f.Exec(t, `UPDATE agent SET name = 'Orchestrator', tier_role = NULL WHERE id = $1`, agentID)
	f.Exec(t, `UPDATE issue SET assignee_type = 'agent', assignee_id = $1 WHERE id = $2`, agentID, util.UUIDToString(issueID))

	// Helper to insert a non-tiered running task for (issue, agent) and fail it
	// with zero-output idle_watchdog.
	runAndFailWatchdog := func() db.AgentTaskQueue {
		t.Helper()
		taskID := f.Task(t, agentID, testutil.Cols{
			"issue_id":      util.UUIDToString(issueID),
			"runtime_id":    testutil.Raw("(SELECT runtime_id FROM agent WHERE id='" + agentID + "')"),
			"status":        "running",
			"workflow_step": "in_progress",
		})
		failed, _, err := svc.FailTaskWithReport(ctx, parseTestUUID(t, taskID), protocol.TaskFailRequest{
			Error:              "agent produced no first message and no tool call within 2m30s; force-stopped by first-output watchdog",
			FailureReason:      taskfailure.ReasonIdleWatchdog.String(),
			NoToolCallsStarted: true,
			OutputBytes:        0,
		})
		if err != nil {
			t.Fatalf("FailTaskWithReport(%s): %v", taskID, err)
		}
		return *failed
	}

	// Strike 1: FailTask records strike 1 + backoff; DecideFailedIssueRun must
	// NOT leave an immediately claimable ('queued') task.
	failed1 := runAndFailWatchdog()
	d1 := svc.DecideFailedIssueRun(ctx, failed1)
	if queued := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status = 'queued'`, util.UUIDToString(issueID)); queued != 0 {
		t.Fatalf("after strike 1 (outcome=%q): queued tasks = %d, want 0 (must be deferred)", d1.Outcome, queued)
	}
	// Cancel any deferred row so strike 2 starts from a clean pending slot.
	f.Exec(t, `UPDATE agent_task_queue SET status = 'cancelled' WHERE issue_id = $1 AND status = 'deferred'`, util.UUIDToString(issueID))
	// Avoid the 2m dedupe guard masking the breaker assertion.
	f.Exec(t, `UPDATE agent_task_queue SET created_at = now() - interval '10 minutes' WHERE issue_id = $1`, util.UUIDToString(issueID))

	// Strike 2: FailTask trips the 2-strike breaker; DecideFailedIssueRun must
	// suppress with no task created at all.
	failed2 := runAndFailWatchdog()
	d2 := svc.DecideFailedIssueRun(ctx, failed2)
	if d2.Outcome != "suppressed:idle_watchdog_breaker" {
		t.Fatalf("after strike 2: outcome = %q, want %q", d2.Outcome, "suppressed:idle_watchdog_breaker")
	}
	if pending := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND status IN ('queued', 'deferred')`, util.UUIDToString(issueID)); pending != 0 {
		t.Fatalf("after strike 2: pending (queued/deferred) tasks = %d, want 0", pending)
	}

	// Human action (member comment/assignment) must still enqueue immediately
	// even while the breaker is open.
	var memberID pgtype.UUID
	if err := f.Pool.QueryRow(ctx, `SELECT user_id FROM member WHERE workspace_id = $1 LIMIT 1`, parseTestUUID(t, f.WorkspaceID)).Scan(&memberID); err != nil {
		t.Fatalf("lookup workspace member: %v", err)
	}
	issue := mustGetIssue(t, f, issueID)
	humanTask, err := svc.EnqueueTaskForIssueByActor(ctx, issue, memberID)
	if err != nil {
		t.Fatalf("member enqueue while breaker open failed: %v", err)
	}
	if humanTask.Status != "queued" {
		t.Fatalf("member enqueue status = %q, want queued", humanTask.Status)
	}
}
