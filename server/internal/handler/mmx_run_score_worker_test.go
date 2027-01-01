package handler

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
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
			now() - interval '8 minutes',
			CASE WHEN $4 = 'cancelled' THEN now() - interval '10 minutes' ELSE now() - interval '1 minute' END,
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
		acEvidence != nil || skills != nil || warm != nil || cost != nil || tier != nil {
		t.Fatal("unsourced metrics must be NULL, never 0")
	}
	// Identity is derived server-side, so it is set even for an otherwise
	// unsourced run.
	if identity == nil {
		t.Fatal("identity_score must be derived, not NULL")
	}
}

func TestMmxRunScoreWorker_IdentityChecks(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score identity")
	agentID := dbfx.Agent(t, "mmx-run-score-identity-agent", testRuntimeID)
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	// Two comments break the budget; the system row must not count as a third.
	for _, kind := range []string{"comment", "comment", "system"} {
		dbfx.Insert(t, "comment", testutil.Cols{
			"workspace_id": testWorkspaceID, "issue_id": issueID, "author_type": "agent",
			"author_id": agentID, "content": "done", "type": kind, "source_task_id": taskID,
		})
	}
	runMmxWorkerUntilScored(t, []string{taskID})

	var score int
	var commentOK, handoffOK bool
	var turnEnd *bool
	if err := testPool.QueryRow(context.Background(), `
		SELECT identity_score,
		       (identity_behavior_json->>'comment_budget_ok')::bool,
		       (identity_behavior_json->>'handoff_discipline_ok')::bool,
		       (identity_behavior_json->>'turn_end_legal')::bool
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(&score, &commentOK, &handoffOK, &turnEnd); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if score != 66 || commentOK || !handoffOK || turnEnd != nil {
		t.Fatalf("identity = %d comment=%v handoff=%v turnEnd=%v, want 66 false true nil", score, commentOK, handoffOK, turnEnd)
	}
}

func TestMmxRunScoreWorker_ZeroMessageTaskHasNullToolCallsAndSkills(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx run score zero messages")
	agentID := dbfx.Agent(t, "mmx-run-score-zero-msg-agent", testRuntimeID)
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", false)
	runMmxWorkerUntilScored(t, []string{taskID})

	var totalTools, skillsLoaded *int
	var skillNames []string
	var skillUtil *float64
	if err := testPool.QueryRow(context.Background(), `
		SELECT total_tool_calls, skills_loaded, skills_loaded_names, skill_utilization_ratio
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(
		&totalTools, &skillsLoaded, &skillNames, &skillUtil); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if totalTools != nil || skillsLoaded != nil || skillNames != nil || skillUtil != nil {
		t.Fatalf("zero-message task: totalTools=%v skillsLoaded=%v skillNames=%v skillUtil=%v; want all NULL",
			totalTools, skillsLoaded, skillNames, skillUtil)
	}
}

func TestMmxRunScoreWorker_WiresExpectedEffTokensAndSkillsLoaded(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()
	issueID := createIssueForMmxIntake(t, "mmx run score inputs and skills")
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}
	if _, err := testPool.Exec(ctx, `UPDATE mmx_task_intake SET expected_eff_tokens = 1000 WHERE issue_id = $1`, issueID); err != nil {
		t.Fatalf("set expected_eff_tokens: %v", err)
	}

	agentID := dbfx.Agent(t, "mmx-run-score-skills-agent", testRuntimeID)
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM task_usage WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM task_context_receipt WHERE task_id = $1`, taskID)
	})

	// 4000 effective tokens vs 1000 expected -> token efficiency = 25.
	// C2 worktime is 20m and task ran 7m -> worktime efficiency = 100.
	// Combined efficiency = (40*100 + 40*25)/80 = 62.5.
	// Outcome = partial_progress (75), weights 0.40 outcome + 0.20 eff -> (30 + 12.5)/0.60 = 70.83 -> 71.
	// Without ExpectedEffTokens wired, eff would be 100 and raw_score would be 83.
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
		VALUES ($1, 'test', 'test-model', 4000, 0, 0, 0)`, taskID); err != nil {
		t.Fatalf("insert task_usage: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_context_receipt (task_id, workspace_id, issue_id, receipt)
		VALUES ($1, $2, $3, '{"resumed_session":false,"sources":[{"kind":"skill"},{"kind":"skill"},{"kind":"skill"}]}'::jsonb)`,
		taskID, testWorkspaceID, issueID); err != nil {
		t.Fatalf("insert task_context_receipt: %v", err)
	}
	// Skill tool-use messages: duplicates and key variants should deduplicate to ["alpha", "beta"].
	msgs := []struct {
		seq   int
		tool  string
		input string
	}{
		{2, "Skill", `{"skill":"alpha"}`},
		{3, "Skill", `{"name":"beta"}`},
		{4, "Skill", `{"command":"alpha"}`},
		{5, "Skill", `{"id":"   "}`},
		{6, "Read", `{"path":"main.go"}`},
	}
	for _, m := range msgs {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_message (task_id, seq, type, tool, input)
			VALUES ($1, $2, 'tool_use', $3, $4::jsonb)`, taskID, m.seq, m.tool, m.input); err != nil {
			t.Fatalf("insert tool-use seq %d: %v", m.seq, err)
		}
	}

	runMmxWorkerUntilScored(t, []string{taskID})

	var rawScore, totalTools, skillsInjected, skillsLoaded *int
	var skillNames []string
	var skillUtil *float64
	if err := testPool.QueryRow(ctx, `
		SELECT raw_score, total_tool_calls, skills_injected, skills_loaded, skills_loaded_names, skill_utilization_ratio
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(
		&rawScore, &totalTools, &skillsInjected, &skillsLoaded, &skillNames, &skillUtil); err != nil {
		t.Fatalf("read scored row: %v", err)
	}
	if rawScore == nil || *rawScore != 71 {
		t.Fatalf("raw_score = %v, want 71 (ExpectedEffTokens wired)", rawScore)
	}
	if totalTools == nil || *totalTools != 5 {
		t.Fatalf("total_tool_calls = %v, want 5", totalTools)
	}
	if skillsInjected == nil || *skillsInjected != 3 {
		t.Fatalf("skills_injected = %v, want 3", skillsInjected)
	}
	if skillsLoaded == nil || *skillsLoaded != 2 {
		t.Fatalf("skills_loaded = %v, want 2", skillsLoaded)
	}
	if !slices.Equal(skillNames, []string{"alpha", "beta"}) {
		t.Fatalf("skills_loaded_names = %v, want [alpha beta]", skillNames)
	}
	wantRatio := 2.0 / 3.0
	if skillUtil == nil || math.Abs(*skillUtil-wantRatio) > 1e-6 {
		t.Fatalf("skill_utilization_ratio = %v, want %.6f", skillUtil, wantRatio)
	}
}
