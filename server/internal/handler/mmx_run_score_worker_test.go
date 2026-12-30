package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
)

// insertMmxScoreTask inserts one terminal, issue-bound task with a text
// message so the worker has output to score.
func insertMmxScoreTask(t *testing.T, agentID, issueID, status, errText, reason string, withOutput bool) string {
	t.Helper()
	ctx := context.Background()
	var taskID string
	err := testPool.QueryRow(ctx, `
		INSERT INTO agent_task_queue (
			agent_id, runtime_id, issue_id, status, priority,
			created_at, dispatched_at, started_at, completed_at, error, failure_reason
		) VALUES (
			$1, $2, $3, $4, 0,
			now() - interval '10 minutes', now() - interval '9 minutes',
			now() - interval '8 minutes', now() - interval '1 minute',
			NULLIF($5, ''), NULLIF($6, '')
		) RETURNING id::text`,
		agentID, testRuntimeID, issueID, status, errText, reason).Scan(&taskID)
	if err != nil {
		t.Fatalf("insert task %s: %v", status, err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM mmx_run_score WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM task_message WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM agent_task_queue WHERE id = $1`, taskID)
	})
	if withOutput {
		if _, err := testPool.Exec(ctx, `INSERT INTO task_message (task_id, seq, type, content) VALUES ($1, 1, 'text', 'done')`, taskID); err != nil {
			t.Fatalf("insert message: %v", err)
		}
	}
	return taskID
}

func runMmxWorkerUntilScored(t *testing.T, taskIDs []string) {
	t.Helper()
	w := &service.MmxRunScoreWorker{Pool: testPool, Flags: testHandler.FeatureFlags}
	// The batch is shared with other tests' rows, so tick until ours are scored.
	for i := 0; i < 20; i++ {
		if _, err := w.Tick(context.Background()); err != nil {
			t.Fatalf("tick: %v", err)
		}
		if countMmxRunScores(t, taskIDs) == len(taskIDs) {
			return
		}
	}
	t.Fatalf("fixture tasks were not scored: %d of %d", countMmxRunScores(t, taskIDs), len(taskIDs))
}

func countMmxRunScores(t *testing.T, taskIDs []string) int {
	t.Helper()
	n := 0
	for _, id := range taskIDs {
		var c int
		if err := testPool.QueryRow(context.Background(), `SELECT COUNT(*) FROM mmx_run_score WHERE task_id = $1`, id).Scan(&c); err != nil {
			t.Fatalf("count: %v", err)
		}
		n += c
	}
	return n
}

func TestMmxRunScoreWorker_InProgressLocksIntake(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score lock on in_progress")
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}

	w := httptest.NewRecorder()
	req := newRequest("PUT", "/api/issues/"+issueID+"?workspace_id="+testWorkspaceID, map[string]any{"status": "in_progress"})
	req = withURLParams(req, "id", issueID)
	testHandler.UpdateIssue(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateIssue to in_progress: %d %s", w.Code, w.Body.String())
	}

	var locked bool
	var tier string
	if err := testPool.QueryRow(context.Background(),
		`SELECT locked_at IS NOT NULL, complexity_tier FROM mmx_task_intake WHERE issue_id = $1`, issueID).Scan(&locked, &tier); err != nil {
		t.Fatalf("read intake: %v", err)
	}
	if !locked || tier != "C2" {
		t.Fatalf("locked=%v tier=%q; want locked=true tier=C2", locked, tier)
	}
}

func TestMmxRunScoreWorker_FlagOffLocksNothingAndWritesNothing(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, false)
	issueID := createIssueForMmxIntake(t, "mmx run score flag off")
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	req := newRequest("PUT", "/api/issues/"+issueID+"?workspace_id="+testWorkspaceID, map[string]any{"status": "in_progress"})
	req = withURLParams(req, "id", issueID)
	testHandler.UpdateIssue(w, req)

	var locked bool
	if err := testPool.QueryRow(context.Background(),
		`SELECT locked_at IS NOT NULL FROM mmx_task_intake WHERE issue_id = $1`, issueID).Scan(&locked); err != nil {
		t.Fatalf("read intake: %v", err)
	}
	if locked {
		t.Fatal("flag off: in_progress must not lock the intake")
	}

	agentID := dbfx.Agent(t, "mmx-run-score-flag-off-agent", testRuntimeID)
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	wk := &service.MmxRunScoreWorker{Pool: testPool, Flags: testHandler.FeatureFlags}
	if n, err := wk.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("flag off tick: n=%d err=%v; want 0, nil", n, err)
	}
	if got := countMmxRunScores(t, []string{taskID}); got != 0 {
		t.Fatalf("flag off wrote %d rows", got)
	}
}

func TestMmxRunScoreWorker_TerminalStatusesOneRowEach(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score terminal statuses")
	agentID := dbfx.Agent(t, "mmx-run-score-terminal-agent", testRuntimeID)

	completed := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	failed := insertMmxScoreTask(t, agentID, issueID, "failed", "tool crashed", "", true)
	cancelled := insertMmxScoreTask(t, agentID, issueID, "cancelled", "", "", false)
	ids := []string{completed, failed, cancelled}
	runMmxWorkerUntilScored(t, ids)

	// A second tick must not add rows.
	wk := &service.MmxRunScoreWorker{Pool: testPool, Flags: testHandler.FeatureFlags}
	if _, err := wk.Tick(context.Background()); err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if got := countMmxRunScores(t, ids); got != 3 {
		t.Fatalf("rows = %d, want exactly one per terminal task (3)", got)
	}

	var outcome string
	var raw *int
	if err := testPool.QueryRow(context.Background(),
		`SELECT outcome_class, raw_score FROM mmx_run_score WHERE task_id = $1`, cancelled).Scan(&outcome, &raw); err != nil {
		t.Fatalf("read cancelled row: %v", err)
	}
	if outcome != "cancelled" || raw != nil {
		t.Fatalf("cancelled: outcome=%q raw=%v; want cancelled and NULL score", outcome, raw)
	}
}

func TestMmxRunScoreWorker_TwoWorkersNoDuplicate(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score two workers")
	agentID := dbfx.Agent(t, "mmx-run-score-two-workers-agent", testRuntimeID)
	ids := []string{
		insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true),
		insertMmxScoreTask(t, agentID, issueID, "failed", "boom", "", true),
	}

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wk := &service.MmxRunScoreWorker{Pool: testPool, Flags: testHandler.FeatureFlags}
			if _, err := wk.Tick(context.Background()); err != nil {
				t.Errorf("concurrent tick: %v", err)
			}
		}()
	}
	wg.Wait()
	runMmxWorkerUntilScored(t, ids)
	if got := countMmxRunScores(t, ids); got != len(ids) {
		t.Fatalf("rows = %d, want %d (no duplicates)", got, len(ids))
	}
}

func TestMmxRunScoreWorker_UnsourcedMetricsStayNull(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score unsourced nulls")
	agentID := dbfx.Agent(t, "mmx-run-score-nulls-agent", testRuntimeID)
	// No usage, no telemetry, no receipt, no intake tier: only outcome and timing exist.
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	runMmxWorkerUntilScored(t, []string{taskID})

	var turns, inputTok, expected, lift, ciFirst, acEvidence, skills, identity *int
	var warm *bool
	var cost *float64
	var tier *string
	if err := testPool.QueryRow(context.Background(), `
		SELECT turns_count, input_tokens, expected_score, harness_lift, ci_first_pass::int,
		       ac_evidence_ratio::int, skills_injected, identity_score, warm_session,
		       cost_usd_est, complexity_tier
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(
		&turns, &inputTok, &expected, &lift, &ciFirst, &acEvidence, &skills, &identity, &warm, &cost, &tier); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if turns != nil || inputTok != nil || expected != nil || lift != nil || ciFirst != nil ||
		acEvidence != nil || skills != nil || identity != nil || warm != nil || cost != nil || tier != nil {
		t.Fatal("unsourced metrics must be NULL, never 0")
	}
}
