package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/pkg/dshhub"
	"github.com/multica-ai/multica/server/pkg/dshsession"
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
	runMmxWorkerWithReaderUntilScored(t, taskIDs, nil)
}

func runMmxWorkerWithReaderUntilScored(
	t *testing.T,
	taskIDs []string,
	readDshEvents func(ctx context.Context, sessionID, workDir string) ([]dshsession.Event, error),
) {
	t.Helper()
	w := &service.MmxRunScoreWorker{
		Pool:          testPool,
		Flags:         testHandler.FeatureFlags,
		ReadDshEvents: readDshEvents,
	}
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
	var commentOK bool
	var handoffOK, turnEnd *bool
	if err := testPool.QueryRow(context.Background(), `
		SELECT identity_score,
		       (identity_behavior_json->>'comment_budget_ok')::bool,
		       (identity_behavior_json->>'handoff_discipline_ok')::bool,
		       (identity_behavior_json->>'turn_end_legal')::bool
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(&score, &commentOK, &handoffOK, &turnEnd); err != nil {
		t.Fatalf("read row: %v", err)
	}
	// No intake expected_handoffs and no lead assignment -> handoff is NULL;
	// identity_score uses the known comment check only (0/10 = 0).
	if score != 0 || commentOK || handoffOK != nil || turnEnd != nil {
		t.Fatalf("identity = %d comment=%v handoff=%v turnEnd=%v, want 0 false nil nil", score, commentOK, handoffOK, turnEnd)
	}
}

func TestMmxRunScoreWorker_IdentityHandoffAndInfraRawNull(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()

	agentID := dbfx.Agent(t, "mmx-run-score-handoff-agent", testRuntimeID)
	peerID := dbfx.Agent(t, "mmx-run-score-handoff-peer", testRuntimeID)
	leadID := dbfx.Agent(t, "mmx-run-score-handoff-lead", testRuntimeID)
	if _, err := testPool.Exec(ctx, `UPDATE agent SET role = 'lead' WHERE id = $1`, leadID); err != nil {
		t.Fatalf("set lead role: %v", err)
	}

	insertHandoff := func(issueID, toID string) {
		t.Helper()
		var id string
		if err := testPool.QueryRow(ctx, `INSERT INTO activity_log (workspace_id, issue_id, actor_type, actor_id, action, details, created_at)
			VALUES ($1, $2, 'agent', $3, 'assignee_changed', $4::jsonb, now() - interval '5 minutes') RETURNING id::text`,
			testWorkspaceID, issueID, agentID, `{"to_id":"`+toID+`"}`).Scan(&id); err != nil {
			t.Fatalf("insert handoff: %v", err)
		}
		t.Cleanup(func() {
			testPool.Exec(context.Background(), `DELETE FROM activity_log WHERE id = $1`, id)
		})
	}

	// Case 1: intake expected_handoffs=1 with 1 non-lead handoff -> true (identity=100).
	issueWithin := createIssueForMmxIntake(t, "mmx handoff within budget")
	if w := putMmxIntake(t, issueWithin, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}
	taskWithin := insertMmxScoreTask(t, agentID, issueWithin, "completed", "", "", true)
	insertHandoff(issueWithin, peerID)

	// Case 2: intake expected_handoffs=1 with 2 non-lead handoffs -> false (identity=33).
	issueOver := createIssueForMmxIntake(t, "mmx handoff over budget")
	if w := putMmxIntake(t, issueOver, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}
	taskOver := insertMmxScoreTask(t, agentID, issueOver, "completed", "", "", true)
	insertHandoff(issueOver, peerID)
	insertHandoff(issueOver, peerID)

	// Case 3: no intake, assignment to deprecated lead role -> false (identity=33).
	issueLead := createIssueForMmxIntake(t, "mmx handoff to lead")
	taskLead := insertMmxScoreTask(t, agentID, issueLead, "completed", "", "", true)
	insertHandoff(issueLead, leadID)

	// Case 4: infra failure must keep raw_score NULL even though identity is set.
	issueInfra := createIssueForMmxIntake(t, "mmx infra raw null")
	taskInfra := insertMmxScoreTask(t, agentID, issueInfra, "failed", "429 quota exceeded", "", true)

	runMmxWorkerUntilScored(t, []string{taskWithin, taskOver, taskLead, taskInfra})

	for _, tc := range []struct {
		name        string
		taskID      string
		wantScore   int
		wantHandoff bool
	}{
		{"within", taskWithin, 100, true},
		{"over", taskOver, 33, false},
		{"lead", taskLead, 33, false},
	} {
		var score int
		var handoff bool
		if err := testPool.QueryRow(ctx, `
			SELECT identity_score, (identity_behavior_json->>'handoff_discipline_ok')::bool
			FROM mmx_run_score WHERE task_id = $1`, tc.taskID).Scan(&score, &handoff); err != nil {
			t.Fatalf("%s read row: %v", tc.name, err)
		}
		if score != tc.wantScore || handoff != tc.wantHandoff {
			t.Fatalf("%s: identity=%d handoff=%v, want %d %v", tc.name, score, handoff, tc.wantScore, tc.wantHandoff)
		}
	}

	var infraRaw *int
	var infraFlag bool
	if err := testPool.QueryRow(ctx, `SELECT raw_score, infra_failure FROM mmx_run_score WHERE task_id = $1`, taskInfra).Scan(&infraRaw, &infraFlag); err != nil {
		t.Fatalf("read infra row: %v", err)
	}
	if infraRaw != nil || !infraFlag {
		t.Fatalf("infra: raw_score=%v infra_failure=%v; want nil true", infraRaw, infraFlag)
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

	suffix := uuid.NewString()[:8]
	obsRTID := uuid.NewString()
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"id":           obsRTID,
		"workspace_id": testWorkspaceID,
		"name":         "mmx-obs-rt-" + suffix,
		"runtime_mode": "local",
		"provider":     "claude",
		"status":       "online",
		"device_info":  "test",
	})
	agentID := dbfx.Agent(t, "mmx-run-score-skills-agent", obsRTID)
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":      issueID,
		"runtime_id":    obsRTID,
		"status":        "completed",
		"created_at":    time.Now().Add(-10 * time.Minute),
		"dispatched_at": time.Now().Add(-9 * time.Minute),
		"started_at":    time.Now().Add(-8 * time.Minute),
		"completed_at":  time.Now().Add(-1 * time.Minute),
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM mmx_run_score WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM task_usage WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM task_context_receipt WHERE task_id = $1`, taskID)
		testPool.Exec(context.Background(), `DELETE FROM task_message WHERE task_id = $1`, taskID)
	})

	// 4000 effective tokens vs 1000 expected -> token efficiency = 25.
	// C2 worktime is 20m and task ran 7m -> worktime efficiency = 100.
	// Combined efficiency = (40*100 + 40*25)/80 = 62.5.
	// Identity = 100 (0 comments, 0 handoffs <= C2 expected_handoffs 1).
	// Weights 0.40 outcome (75) + 0.20 eff (62.5) + 0.20 identity (100)
	//   -> (30 + 12.5 + 20)/0.80 = 78.125 -> 78.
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
	var skillUtil, worktimeRatio *float64
	if err := testPool.QueryRow(ctx, `
		SELECT raw_score, total_tool_calls, skills_injected, skills_loaded, skills_loaded_names, skill_utilization_ratio, worktime_ratio
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(
		&rawScore, &totalTools, &skillsInjected, &skillsLoaded, &skillNames, &skillUtil, &worktimeRatio); err != nil {
		t.Fatalf("read scored row: %v", err)
	}
	if rawScore == nil || *rawScore != 78 {
		t.Fatalf("raw_score = %v, want 78 (ExpectedEffTokens and Identity wired)", rawScore)
	}
	if worktimeRatio == nil || math.Abs(*worktimeRatio-(7.0/20.0)) > 0.02 {
		t.Fatalf("worktime_ratio = %v, want ~0.35 (7m / 20m C2 budget)", worktimeRatio)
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

func TestMmxRunScoreWorker_LowercaseSkillToolInTaskMessage(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()
	issueID := createIssueForMmxIntake(t, "mmx run score lowercase skill")
	dshRTID := uuid.NewString()
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"id":           dshRTID,
		"workspace_id": testWorkspaceID,
		"name":         "mmx-dsh-lower-rt-" + uuid.NewString()[:8],
		"runtime_mode": "local",
		"provider":     "dsh",
		"status":       "online",
		"device_info":  "test",
	})
	agentID := dbfx.Agent(t, "mmx-run-score-lowercase-skill-agent", dshRTID)
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET runtime_id = $2 WHERE id = $1`, taskID, dshRTID); err != nil {
		t.Fatalf("set runtime_id: %v", err)
	}

	for _, m := range []struct {
		seq   int
		tool  string
		input string
	}{
		{2, "skill", `{"skill":"alpha"}`},
		{3, "Skill", `{"name":"beta"}`},
		{4, "SKILL", `{"command":"alpha"}`},
	} {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_message (task_id, seq, type, tool, input)
			VALUES ($1, $2, 'tool_use', $3, $4::jsonb)`, taskID, m.seq, m.tool, m.input); err != nil {
			t.Fatalf("insert tool-use seq %d: %v", m.seq, err)
		}
	}

	runMmxWorkerUntilScored(t, []string{taskID})

	var skillsLoaded *int
	var skillNames []string
	if err := testPool.QueryRow(ctx, `
		SELECT skills_loaded, skills_loaded_names
		FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(&skillsLoaded, &skillNames); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if skillsLoaded == nil || *skillsLoaded != 2 {
		t.Fatalf("skills_loaded = %v, want 2", skillsLoaded)
	}
	if !slices.Equal(skillNames, []string{"alpha", "beta"}) {
		t.Fatalf("skills_loaded_names = %v, want [alpha beta]", skillNames)
	}
}

func TestMmxRunScoreWorker_DshFallbackZeroMessagesAndQuestionOnly(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()
	issueID := createIssueForMmxIntake(t, "mmx run score dsh fallback")
	dshRTID := uuid.NewString()
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"id":           dshRTID,
		"workspace_id": testWorkspaceID,
		"name":         "mmx-dsh-fallback-rt-" + uuid.NewString()[:8],
		"runtime_mode": "local",
		"provider":     "dsh",
		"status":       "online",
		"device_info":  "test",
	})
	agentID := dbfx.Agent(t, "mmx-run-score-dsh-fallback-agent", dshRTID)

	// Task 1: zero task_message rows (typical MESSAGE_SINK=dsh run).
	taskZero := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", false)
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM task_context_receipt WHERE task_id = $1`, taskZero)
	})
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2, session_id = $3, work_dir = $4 WHERE id = $1`,
		taskZero, dshRTID, "dsh-sess-zero", "/tmp/dsh-zero"); err != nil {
		t.Fatalf("set session_id on taskZero: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_context_receipt (task_id, workspace_id, issue_id, receipt)
		VALUES ($1, $2, $3, '{"resumed_session":false,"sources":[{"kind":"skill"},{"kind":"skill"}]}'::jsonb)`,
		taskZero, testWorkspaceID, issueID); err != nil {
		t.Fatalf("insert receipt for taskZero: %v", err)
	}

	// Task 2: question-only task_message row (MESSAGE_SINK=dsh forwards only question).
	taskQuestion := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", false)
	if _, err := testPool.Exec(ctx, `
		UPDATE agent_task_queue SET runtime_id = $2, session_id = $3, work_dir = $4 WHERE id = $1`,
		taskQuestion, dshRTID, "dsh-sess-question", "/tmp/dsh-question"); err != nil {
		t.Fatalf("set session_id on taskQuestion: %v", err)
	}
	if _, err := testPool.Exec(ctx, `
		INSERT INTO task_message (task_id, seq, type, content) VALUES ($1, 1, 'question', 'clarify?')`, taskQuestion); err != nil {
		t.Fatalf("insert question row: %v", err)
	}

	var startedZero, startedQuestion time.Time
	if err := testPool.QueryRow(ctx, `SELECT started_at FROM agent_task_queue WHERE id = $1`, taskZero).Scan(&startedZero); err != nil {
		t.Fatalf("read started_at zero: %v", err)
	}
	if err := testPool.QueryRow(ctx, `SELECT started_at FROM agent_task_queue WHERE id = $1`, taskQuestion).Scan(&startedQuestion); err != nil {
		t.Fatalf("read started_at question: %v", err)
	}

	reader := func(_ context.Context, sessionID, workDir string) ([]dshsession.Event, error) {
		switch sessionID {
		case "dsh-sess-zero":
			if workDir != "/tmp/dsh-zero" {
				t.Errorf("workDir for taskZero = %q, want /tmp/dsh-zero", workDir)
			}
			firstOut := startedZero.Add(12 * time.Second).UnixMilli()
			later := startedZero.Add(25 * time.Second).UnixMilli()
			return []dshsession.Event{
				{
					Type: "assistant/message",
					Seq:  1,
					Time: firstOut,
					Data: json.RawMessage(`{"message":{"role":"assistant","content":[{"type":"reasoning","text":"plan"},{"type":"text","text":"done"}]}}`),
				},
				{
					Type: "tool/call",
					Seq:  2,
					Time: later,
					Data: json.RawMessage(`{"callId":"c1","name":"skill","arguments":"{\"skill\":\"alpha\"}"}`),
				},
				{
					Type: "tool/call",
					Seq:  3,
					Time: later,
					Data: json.RawMessage(`{"callId":"c2","name":"Skill","arguments":"{\"name\":\"beta\"}"}`),
				},
				{
					Type: "tool/call",
					Seq:  4,
					Time: later,
					Data: json.RawMessage(`{"callId":"c3","name":"mcp__github__list_issues","arguments":"{}"}`),
				},
			}, nil
		case "dsh-sess-question":
			firstOut := startedQuestion.Add(7 * time.Second).UnixMilli()
			return []dshsession.Event{
				{
					Type: "tool/call",
					Seq:  1,
					Time: firstOut,
					Data: json.RawMessage(`{"callId":"q1","name":"skill","arguments":"{\"skill\":\"gamma\"}"}`),
				},
				{
					Type: "assistant/message",
					Seq:  2,
					Time: startedQuestion.Add(10 * time.Second).UnixMilli(),
					Data: json.RawMessage(`{"message":{"role":"assistant","content":[{"type":"text","text":"resolved"}]}}`),
				},
			}, nil
		default:
			return nil, dshsession.ErrNoSession
		}
	}

	runMmxWorkerWithReaderUntilScored(t, []string{taskZero, taskQuestion}, reader)

	var outcome string
	var ttfo, skillUtil *float64
	var totalTools, skillsLoaded *int
	var skillNames, mcpServers []string
	var toolsJSON []byte
	if err := testPool.QueryRow(ctx, `
		SELECT outcome_class, time_to_first_output_sec, total_tool_calls,
		       tools_used_json, mcp_servers_used, skills_loaded,
		       skills_loaded_names, skill_utilization_ratio
		FROM mmx_run_score WHERE task_id = $1`, taskZero).Scan(
		&outcome, &ttfo, &totalTools, &toolsJSON, &mcpServers, &skillsLoaded, &skillNames, &skillUtil); err != nil {
		t.Fatalf("read taskZero score: %v", err)
	}
	if outcome != "partial_progress" {
		t.Fatalf("taskZero outcome_class = %q, want partial_progress", outcome)
	}
	if ttfo == nil || math.Abs(*ttfo-12.0) > 0.05 {
		t.Fatalf("taskZero time_to_first_output_sec = %v, want ~12.0", ttfo)
	}
	if totalTools == nil || *totalTools != 3 {
		t.Fatalf("taskZero total_tool_calls = %v, want 3", totalTools)
	}
	var toolCounts map[string]int64
	if err := json.Unmarshal(toolsJSON, &toolCounts); err != nil {
		t.Fatalf("unmarshal tools_used_json: %v", err)
	}
	if toolCounts["skill"] != 1 || toolCounts["Skill"] != 1 || toolCounts["mcp__github__list_issues"] != 1 {
		t.Fatalf("taskZero tools_used_json = %v, want skill=1 Skill=1 mcp__github__list_issues=1", toolCounts)
	}
	if !slices.Equal(mcpServers, []string{"github"}) {
		t.Fatalf("taskZero mcp_servers_used = %v, want [github]", mcpServers)
	}
	if skillsLoaded == nil || *skillsLoaded != 2 {
		t.Fatalf("taskZero skills_loaded = %v, want 2", skillsLoaded)
	}
	if !slices.Equal(skillNames, []string{"alpha", "beta"}) {
		t.Fatalf("taskZero skills_loaded_names = %v, want [alpha beta]", skillNames)
	}
	if skillUtil == nil || math.Abs(*skillUtil-1.0) > 1e-6 {
		t.Fatalf("taskZero skill_utilization_ratio = %v, want 1.0", skillUtil)
	}

	var qOutcome string
	var qTTFO *float64
	var qTools, qSkillsLoaded *int
	var qSkillNames []string
	if err := testPool.QueryRow(ctx, `
		SELECT outcome_class, time_to_first_output_sec, total_tool_calls, skills_loaded, skills_loaded_names
		FROM mmx_run_score WHERE task_id = $1`, taskQuestion).Scan(
		&qOutcome, &qTTFO, &qTools, &qSkillsLoaded, &qSkillNames); err != nil {
		t.Fatalf("read taskQuestion score: %v", err)
	}
	if qOutcome != "partial_progress" {
		t.Fatalf("taskQuestion outcome_class = %q, want partial_progress", qOutcome)
	}
	if qTTFO == nil || math.Abs(*qTTFO-7.0) > 0.05 {
		t.Fatalf("taskQuestion time_to_first_output_sec = %v, want ~7.0", qTTFO)
	}
	if qTools == nil || *qTools != 1 {
		t.Fatalf("taskQuestion total_tool_calls = %v, want 1", qTools)
	}
	if qSkillsLoaded == nil || *qSkillsLoaded != 1 || !slices.Equal(qSkillNames, []string{"gamma"}) {
		t.Fatalf("taskQuestion skills = (%v, %v), want (1, [gamma])", qSkillsLoaded, qSkillNames)
	}
}

func TestMmxRunScoreWorker_DshMissingSessionFallsBackToNoOp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()
	issueID := createIssueForMmxIntake(t, "mmx run score dsh missing session")
	agentID := dbfx.Agent(t, "mmx-run-score-dsh-missing-agent", testRuntimeID)

	taskSessionErr := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", false)
	taskHubErr := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", false)
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET session_id = 'dsh-missing-local' WHERE id = $1`, taskSessionErr); err != nil {
		t.Fatalf("set session_id local: %v", err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE agent_task_queue SET session_id = 'dsh-missing-hub' WHERE id = $1`, taskHubErr); err != nil {
		t.Fatalf("set session_id hub: %v", err)
	}

	reader := func(_ context.Context, sessionID, _ string) ([]dshsession.Event, error) {
		if sessionID == "dsh-missing-hub" {
			return nil, dshhub.ErrNoSession
		}
		return nil, dshsession.ErrNoSession
	}

	runMmxWorkerWithReaderUntilScored(t, []string{taskSessionErr, taskHubErr}, reader)

	for _, tc := range []struct {
		name   string
		taskID string
	}{
		{"dshsession.ErrNoSession", taskSessionErr},
		{"dshhub.ErrNoSession", taskHubErr},
	} {
		var outcome string
		var ttfo, skillUtil *float64
		var totalTools, skillsLoaded *int
		var skillNames []string
		if err := testPool.QueryRow(ctx, `
			SELECT outcome_class, time_to_first_output_sec, total_tool_calls,
			       skills_loaded, skills_loaded_names, skill_utilization_ratio
			FROM mmx_run_score WHERE task_id = $1`, tc.taskID).Scan(
			&outcome, &ttfo, &totalTools, &skillsLoaded, &skillNames, &skillUtil); err != nil {
			t.Fatalf("%s read row: %v", tc.name, err)
		}
		if outcome != "no_op" {
			t.Fatalf("%s outcome_class = %q, want no_op", tc.name, outcome)
		}
		if ttfo != nil || totalTools != nil || skillsLoaded != nil || skillNames != nil || skillUtil != nil {
			t.Fatalf("%s: ttfo=%v totalTools=%v skillsLoaded=%v skillNames=%v skillUtil=%v; want all NULL",
				tc.name, ttfo, totalTools, skillsLoaded, skillNames, skillUtil)
		}
	}
}

func TestMmxRunScoreWorker_WorktimeRatioAndInfraFailureGuards(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	model := "mmx-wt-model-" + suffix
	dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "mmx wt tier " + suffix,
		"model":        model,
		"cost_model":   "token_quota",
		"cost_config":  mmxJSONB(`{"input_per_1m_usd": 3.0, "output_per_1m_usd": 15.0}`),
	})

	issueID := createIssueForMmxIntake(t, "mmx worktime ratio and infra guard")
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake: %d %s", w.Code, w.Body.String())
	}
	agentID := dbfx.Agent(t, "mmx-wt-agent-"+suffix, testRuntimeID)

	goodTask := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	infraTask := insertMmxScoreTask(t, agentID, issueID, "failed", "429 rate limit exceeded", "", true)
	t.Cleanup(func() {
		for _, id := range []string{goodTask, infraTask} {
			testPool.Exec(context.Background(), `DELETE FROM task_usage WHERE task_id = $1`, id)
			testPool.Exec(context.Background(), `DELETE FROM task_step_telemetry WHERE task_id = $1`, id)
		}
	})

	for _, id := range []string{goodTask, infraTask} {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
			VALUES ($1, 'test', $2, 1000000, 0, 0, 0)`, id, model); err != nil {
			t.Fatalf("insert task_usage: %v", err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_step_telemetry (task_id, seq, step_index, event_kind, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, context_tokens, duration_ms, metadata)
			VALUES ($1, 1, 1, 'step', $2, 1000, 100, 0, 0, 1000, 100, '{}'::jsonb),
			       ($1, 2, 2, 'step', $2, 1000, 100, 0, 0, 1000, 100, '{}'::jsonb),
			       ($1, 3, 3, 'step', $2, 1000, 100, 0, 0, 1000, 100, '{}'::jsonb)`, id, model); err != nil {
			t.Fatalf("insert task_step_telemetry: %v", err)
		}
	}

	runMmxWorkerUntilScored(t, []string{goodTask, infraTask})

	// Non-infra task: worktime_ratio = 7m / 20m = 0.35, cost_per_complexity = $3.0 / 1.5 = 2.0, turns_ratio = 15 / 3 = 5.0.
	// identity_score is derived server-side, while digest_bypass_ok stays NULL.
	var goodWT, goodCostCx, goodTurns *float64
	var goodIdentity *int
	var goodDigest *bool
	var goodInfra bool
	if err := testPool.QueryRow(ctx, `
		SELECT infra_failure, worktime_ratio, cost_per_complexity, turns_ratio, identity_score, digest_bypass_ok
		FROM mmx_run_score WHERE task_id = $1`, goodTask).Scan(
		&goodInfra, &goodWT, &goodCostCx, &goodTurns, &goodIdentity, &goodDigest); err != nil {
		t.Fatalf("read good row: %v", err)
	}
	if goodInfra {
		t.Fatalf("good task infra_failure = true, want false")
	}
	if goodWT == nil || math.Abs(*goodWT-(7.0/20.0)) > 0.02 {
		t.Fatalf("good task worktime_ratio = %v, want ~0.35", goodWT)
	}
	if goodCostCx == nil || math.Abs(*goodCostCx-2.0) > 1e-6 {
		t.Fatalf("good task cost_per_complexity = %v, want 2.0", goodCostCx)
	}
	if goodTurns == nil || math.Abs(*goodTurns-5.0) > 1e-6 {
		t.Fatalf("good task turns_ratio = %v, want 5.0", goodTurns)
	}
	if goodIdentity == nil {
		t.Fatalf("good task identity_score = nil, want derived non-NULL score")
	}
	if goodDigest != nil {
		t.Fatalf("unsourced digest_bypass_ok=%v; want NULL", goodDigest)
	}

	// Infra-failed task: efficiency ratios must all be NULL.
	var infraWT, infraCostCx, infraTurns *float64
	var isInfra bool
	if err := testPool.QueryRow(ctx, `
		SELECT infra_failure, worktime_ratio, cost_per_complexity, turns_ratio
		FROM mmx_run_score WHERE task_id = $1`, infraTask).Scan(
		&isInfra, &infraWT, &infraCostCx, &infraTurns); err != nil {
		t.Fatalf("read infra row: %v", err)
	}
	if !isInfra {
		t.Fatalf("infra task infra_failure = false, want true")
	}
	if infraWT != nil || infraCostCx != nil || infraTurns != nil {
		t.Fatalf("infra task efficiency ratios must be NULL: wt=%v costPerCx=%v turns=%v",
			infraWT, infraCostCx, infraTurns)
	}
}

func TestMmxRunScoreWorker_AttachedNeverCalledMCPAndUnobservableSkillRuntime(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	ctx := context.Background()

	suffix := uuid.NewString()[:8]
	// 1. Freebuff native runtime: cannot observe skill loads or MCP calls.
	// Must store NULL for both and add nothing to skills_by_role, mcp_servers_by_role, or prune_set.
	unobsRTID := uuid.NewString()
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"id":           unobsRTID,
		"workspace_id": testWorkspaceID,
		"name":         "mmx-unobs-rt-" + suffix,
		"runtime_mode": "local",
		"provider":     "freebuff",
		"status":       "online",
		"device_info":  "test",
	})
	unobsRole := "unobs-role-" + suffix
	unobsAgent := dbfx.Agent(t, "mmx-unobs-agent-"+suffix, unobsRTID, testutil.Cols{"role": unobsRole})
	issueID := createIssueForMmxIntake(t, "mmx attached mcp and unobservable skill runtime")
	unobsTask := dbfx.Task(t, unobsAgent, testutil.Cols{
		"issue_id":     issueID,
		"runtime_id":   unobsRTID,
		"status":       "completed",
		"created_at":   time.Now().Add(-5 * time.Minute),
		"started_at":   time.Now().Add(-4 * time.Minute),
		"completed_at": time.Now().Add(-3 * time.Minute),
	})

	// 2. Claude runtime: observable MCP calls, attached never-called MCP must yield attached_runs=1, used_runs=0.
	obsRTID := uuid.NewString()
	dbfx.Insert(t, "agent_runtime", testutil.Cols{
		"id":           obsRTID,
		"workspace_id": testWorkspaceID,
		"name":         "mmx-claude-mcp-rt-" + suffix,
		"runtime_mode": "local",
		"provider":     "claude",
		"status":       "online",
		"device_info":  "test",
	})
	obsRole := "obs-mcp-role-" + suffix
	obsAgent := dbfx.Agent(t, "mmx-claude-mcp-agent-"+suffix, obsRTID, testutil.Cols{"role": obsRole})
	obsTask := dbfx.Task(t, obsAgent, testutil.Cols{
		"issue_id":     issueID,
		"runtime_id":   obsRTID,
		"status":       "completed",
		"created_at":   time.Now().Add(-5 * time.Minute),
		"started_at":   time.Now().Add(-4 * time.Minute),
		"completed_at": time.Now().Add(-3 * time.Minute),
	})
	t.Cleanup(func() {
		for _, id := range []string{unobsTask, obsTask} {
			testPool.Exec(context.Background(), `DELETE FROM mmx_run_score WHERE task_id = $1`, id)
			testPool.Exec(context.Background(), `DELETE FROM task_context_receipt WHERE task_id = $1`, id)
			testPool.Exec(context.Background(), `DELETE FROM task_message WHERE task_id = $1`, id)
		}
	})
	for _, tc := range []struct {
		taskID  string
		receipt string
	}{
		{unobsTask, `{"resumed_session":false,"mcp_servers":["unused-mcp"],"sources":[{"kind":"skill","name":"unobs-skill"}]}`},
		{obsTask, `{"resumed_session":false,"mcp_servers":["unused-mcp"]}`},
	} {
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_context_receipt (task_id, workspace_id, issue_id, receipt)
			VALUES ($1, $2, $3, $4::jsonb)`,
			tc.taskID, testWorkspaceID, issueID, tc.receipt); err != nil {
			t.Fatalf("insert receipt for %s: %v", tc.taskID, err)
		}
		if _, err := testPool.Exec(ctx, `
			INSERT INTO task_message (task_id, seq, type, content)
			VALUES ($1, 1, 'text', 'done without calling unused-mcp')`, tc.taskID); err != nil {
			t.Fatalf("insert text msg for %s: %v", tc.taskID, err)
		}
	}

	runMmxWorkerUntilScored(t, []string{unobsTask, obsTask})

	var skillsLoaded *int
	var skillNames, mcpUsed []string
	var scoringVersion int
	if err := testPool.QueryRow(ctx, `
		SELECT skills_loaded, skills_loaded_names, mcp_servers_used, scoring_version
		FROM mmx_run_score WHERE task_id = $1`, unobsTask).Scan(
		&skillsLoaded, &skillNames, &mcpUsed, &scoringVersion); err != nil {
		t.Fatalf("read freebuff scored row: %v", err)
	}
	if scoringVersion != service.MmxScoringVersion {
		t.Fatalf("scoring_version = %d, want %d", scoringVersion, service.MmxScoringVersion)
	}
	if skillsLoaded != nil || skillNames != nil {
		t.Fatalf("freebuff runtime must store NULL skills_loaded/names, got loaded=%v names=%v", skillsLoaded, skillNames)
	}
	if mcpUsed != nil {
		t.Fatalf("freebuff runtime must store NULL mcp_servers_used, got %#v", mcpUsed)
	}

	var obsMCPUsed []string
	if err := testPool.QueryRow(ctx, `SELECT mcp_servers_used FROM mmx_run_score WHERE task_id = $1`, obsTask).Scan(&obsMCPUsed); err != nil {
		t.Fatalf("read claude scored row: %v", err)
	}
	if obsMCPUsed == nil || len(obsMCPUsed) != 0 {
		t.Fatalf("claude attached never-called MCP must yield empty non-nil mcp_servers_used, got %#v", obsMCPUsed)
	}

	var cellsResp struct {
		SkillsByRole     map[string][]rollupSkillCount `json:"skills_by_role"`
		McpServersByRole map[string][]rollupMCPCount   `json:"mcp_servers_by_role"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &cellsResp)
	if arr := cellsResp.SkillsByRole[unobsRole]; len(arr) != 0 {
		t.Fatalf("freebuff runtime leaked skills_by_role[%s] = %+v, want empty", unobsRole, arr)
	}
	if arr := cellsResp.McpServersByRole[unobsRole]; len(arr) != 0 {
		t.Fatalf("freebuff runtime leaked mcp_servers_by_role[%s] = %+v, want empty", unobsRole, arr)
	}
	mcps := cellsResp.McpServersByRole[obsRole]
	if len(mcps) != 1 || mcps[0].Name != "unused-mcp" || mcps[0].AttachedRuns != 1 || mcps[0].UsedRuns != 0 {
		t.Fatalf("mcp_servers_by_role[%s] = %+v, want [{Name:unused-mcp AttachedRuns:1 UsedRuns:0}]", obsRole, mcps)
	}

	var summaryResp struct {
		PruneSet []map[string]any `json:"prune_set"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=summary", &summaryResp)
	for _, entry := range summaryResp.PruneSet {
		if entry["agent_role"] == unobsRole {
			t.Fatalf("freebuff runtime leaked entry into prune_set: %+v", entry)
		}
	}
}
