package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// setMmxIssueStatus moves an issue through the real UpdateIssue handler so the
// lock and retro hooks run exactly as they do in production.
func setMmxIssueStatus(t *testing.T, issueID, status string) {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("PUT", "/api/issues/"+issueID+"?workspace_id="+testWorkspaceID, map[string]any{"status": status})
	req = withURLParams(req, "id", issueID)
	testHandler.UpdateIssue(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateIssue to %s: %d %s", status, w.Code, w.Body.String())
	}
}

// mmxComplexityProperty creates the workspace "complexity" number property the
// intake lock derives its tier from.
// The unique index on (workspace_id, lower(name)) covers archived and
// non-number rows too, so upsert onto the existing row instead of inserting.
func mmxComplexityProperty(t *testing.T) string {
	t.Helper()
	var id string
	if err := testPool.QueryRow(context.Background(),
		`INSERT INTO issue_property (workspace_id, name, type)
		 VALUES ($1::uuid, 'complexity', 'number')
		 ON CONFLICT (workspace_id, LOWER(name))
		 DO UPDATE SET type = 'number', archived_at = NULL, updated_at = now()
		 RETURNING id::text`, testWorkspaceID).Scan(&id); err != nil {
		t.Fatalf("setup: upsert complexity property: %v", err)
	}
	return id
}

func setMmxIssueComplexity(t *testing.T, issueID, propID string, level int) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(),
		`UPDATE issue SET properties = jsonb_build_object($2::text, $3::int) WHERE id = $1::uuid`,
		issueID, propID, level); err != nil {
		t.Fatalf("set complexity: %v", err)
	}
}

// readMmxIntake returns the intake row count, how many are locked, and the tier.
func readMmxIntake(t *testing.T, issueID string) (rows, locked int, tier string) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(),
		`SELECT COUNT(*), COUNT(locked_at), COALESCE(MAX(complexity_tier), '')
		   FROM mmx_task_intake WHERE issue_id = $1::uuid`, issueID).Scan(&rows, &locked, &tier); err != nil {
		t.Fatalf("read intake: %v", err)
	}
	return rows, locked, tier
}

type mmxRetroRunScores struct {
	RunScores []struct {
		TaskID          string `json:"task_id"`
		BaseScore       *int   `json:"base_score"`
		RetroAdjustment *int   `json:"retro_adjustment"`
		AdjustedScore   *int   `json:"adjusted_score"`
	} `json:"run_scores"`
}

func TestMmxIntake_InProgressLocksTierDerivedFromComplexity(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx stage3 derived tier")
	setMmxIssueComplexity(t, issueID, mmxComplexityProperty(t), 7)

	setMmxIssueStatus(t, issueID, "in_progress")

	rows, locked, tier := readMmxIntake(t, issueID)
	if rows != 1 || locked != 1 || tier != "C4" {
		t.Fatalf("rows=%d locked=%d tier=%q; want one locked row with tier C4 (complexity 7)", rows, locked, tier)
	}
}

func TestMmxIntake_InProgressWithoutComplexityLeavesNoLockedRow(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx stage3 no complexity")

	setMmxIssueStatus(t, issueID, "in_progress")

	if rows, locked, _ := readMmxIntake(t, issueID); locked != 0 {
		t.Fatalf("rows=%d locked=%d; want no locked row without a complexity property", rows, locked)
	}
	// A later profile PUT must still succeed: no empty locked row may block it.
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C3"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake after in_progress: %d %s", w.Code, w.Body.String())
	}
}

// A saved profile is locked as saved: in_progress must not overwrite its tier
// with the Complexity-derived one, nor leave the budgets of the old tier behind.
func TestMmxIntake_SavedProfileLockedAsSaved(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx stage3 saved profile beats complexity")
	setMmxIssueComplexity(t, issueID, mmxComplexityProperty(t), 7) // derives C4

	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake C2: %d %s", w.Code, w.Body.String())
	}
	savedWorktime := readMmxWorktime(t, issueID)

	setMmxIssueStatus(t, issueID, "in_progress")

	rows, locked, tier := readMmxIntake(t, issueID)
	if rows != 1 || locked != 1 || tier != "C2" {
		t.Fatalf("rows=%d locked=%d tier=%q; want the saved C2 profile locked as saved", rows, locked, tier)
	}
	if got := readMmxWorktime(t, issueID); got != savedWorktime {
		t.Fatalf("expected_worktime_min=%v after lock, want saved %v (budgets must not change)", got, savedWorktime)
	}
}

// A saved profile with no Complexity property at all is still locked as saved.
func TestMmxIntake_SavedProfileWithoutComplexityIsLocked(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx stage3 saved profile no complexity")

	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C3"}); w.Code != http.StatusOK {
		t.Fatalf("PUT intake C3: %d %s", w.Code, w.Body.String())
	}
	setMmxIssueStatus(t, issueID, "in_progress")

	rows, locked, tier := readMmxIntake(t, issueID)
	if rows != 1 || locked != 1 || tier != "C3" {
		t.Fatalf("rows=%d locked=%d tier=%q; want the saved C3 profile locked", rows, locked, tier)
	}
	// Locked: a later PUT is refused.
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C5"}); w.Code != http.StatusConflict {
		t.Fatalf("PUT after lock: %d, want 409", w.Code)
	}
}

// Neither a saved profile nor a Complexity property: in_progress writes nothing.
func TestMmxIntake_NeitherProfileNorComplexityWritesNothing(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	issueID := createIssueForMmxIntake(t, "mmx stage3 neither")

	setMmxIssueStatus(t, issueID, "in_progress")

	if rows, _, _ := readMmxIntake(t, issueID); rows != 0 {
		t.Fatalf("rows=%d; want no intake row written", rows)
	}
}

func readMmxWorktime(t *testing.T, issueID string) float64 {
	t.Helper()
	var v float64
	if err := testPool.QueryRow(context.Background(),
		`SELECT expected_worktime_min FROM mmx_task_intake WHERE issue_id = $1::uuid`, issueID).Scan(&v); err != nil {
		t.Fatalf("read expected_worktime_min: %v", err)
	}
	return v
}

func TestMmxRetro_CumulativeOnOneRowAndReadBack(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	agentID := dbfx.Agent(t, "mmx-stage3-retro-agent", testRuntimeID)
	issueID := createIssueForMmxIntake(t, "mmx stage3 retro")

	// Owner done happens before any score row exists (review item 4): the
	// event must still land on the score rows the worker writes afterwards.
	setMmxIssueStatus(t, issueID, "done")
	a := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	b := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	runMmxWorkerUntilScored(t, []string{a, b})

	assertRetroSum := func(want int) {
		t.Helper()
		var list mmxRetroRunScores
		getMmxMetrics(t, testHandler.listMmxRunScores, testUserID, "issue_id="+issueID, &list)
		if len(list.RunScores) != 2 {
			t.Fatalf("run-scores returned %d rows, want 2", len(list.RunScores))
		}
		sum := 0
		for _, row := range list.RunScores {
			if row.BaseScore == nil {
				t.Fatalf("task %s: base_score missing on a scored row", row.TaskID)
			}
			retro := 0
			if row.RetroAdjustment != nil {
				retro = *row.RetroAdjustment
			}
			sum += retro
			if row.AdjustedScore == nil || *row.AdjustedScore != *row.BaseScore+retro {
				t.Fatalf("task %s: adjusted_score=%v, want base %d + retro %d", row.TaskID, row.AdjustedScore, *row.BaseScore, retro)
			}
		}
		// Cumulative value lives on exactly one row, so the sum is the issue total.
		if sum != want {
			t.Fatalf("sum of retro_adjustment across rows = %d, want %d (double count if >)", sum, want)
		}
	}

	assertRetroSum(5) // owner_done +5

	setMmxIssueStatus(t, issueID, "todo") // owner_reopen -20 → cumulative -15
	assertRetroSum(-15)
}

func TestMmxRunScoreWorker_CancelledWaitsForSettleDelay(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	agentID := dbfx.Agent(t, "mmx-stage3-settle-agent", testRuntimeID)
	issueID := createIssueForMmxIntake(t, "mmx stage3 settle delay")
	taskID := insertMmxScoreTask(t, agentID, issueID, "cancelled", "", "", true)
	ctx := context.Background()

	// Cancelled one minute ago: inside the 2-minute settle window, so not scored.
	if _, err := testPool.Exec(ctx,
		`UPDATE agent_task_queue SET completed_at = now() - interval '1 minute' WHERE id = $1::uuid`, taskID); err != nil {
		t.Fatalf("set recent completion: %v", err)
	}
	wk := &service.MmxRunScoreWorker{Pool: testPool, Flags: testHandler.FeatureFlags}
	if _, err := wk.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	if got := countMmxRunScores(t, []string{taskID}); got != 0 {
		t.Fatalf("cancelled task scored inside the settle window: %d rows", got)
	}

	// Past the settle delay, late usage has landed: it is scored.
	if _, err := testPool.Exec(ctx,
		`UPDATE agent_task_queue SET completed_at = now() - interval '10 minutes' WHERE id = $1::uuid`, taskID); err != nil {
		t.Fatalf("age task: %v", err)
	}
	runMmxWorkerUntilScored(t, []string{taskID})
}

func TestMmxRunScoreWorker_FailureLedgerStopsAtAttemptCap(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	agentID := dbfx.Agent(t, "mmx-stage3-ledger-agent", testRuntimeID)
	issueID := createIssueForMmxIntake(t, "mmx stage3 failure ledger")
	capped := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	retry := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	ctx := context.Background()
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM mmx_run_score_failure WHERE task_id = $1::uuid`, capped)
		testPool.Exec(context.Background(), `DELETE FROM mmx_run_score_failure WHERE task_id = $1::uuid`, retry)
	})
	// At the cap (3) the task leaves the queue; below it (2) it is retried.
	if _, err := testPool.Exec(ctx,
		`INSERT INTO mmx_run_score_failure (task_id, attempts, last_error) VALUES ($1::uuid, 3, 'stub')`, capped); err != nil {
		t.Fatalf("seed capped ledger row: %v", err)
	}
	if _, err := testPool.Exec(ctx,
		`INSERT INTO mmx_run_score_failure (task_id, attempts, last_error) VALUES ($1::uuid, 2, 'stub')`, retry); err != nil {
		t.Fatalf("seed retry ledger row: %v", err)
	}

	runMmxWorkerUntilScored(t, []string{retry})
	if got := countMmxRunScores(t, []string{capped}); got != 0 {
		t.Fatalf("task at the attempt cap was still scored: %d rows", got)
	}
}

func TestMmxRunScoreWorker_PricingRecordsRegimeAndNullsUnpricedCost(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.MmxRunScoring, true)
	suffix := uuid.NewString()[:8]
	model := "mmx-stage3-hq-" + suffix
	dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "mmx stage3 hq " + suffix,
		"model":        model,
		"cost_model":   "hour_quota",
	})
	agentID := dbfx.Agent(t, "mmx-stage3-pricing-agent", testRuntimeID)
	issueID := createIssueForMmxIntake(t, "mmx stage3 pricing")
	taskID := insertMmxScoreTask(t, agentID, issueID, "completed", "", "", true)
	if _, err := testPool.Exec(context.Background(),
		`INSERT INTO task_usage (task_id, provider, model, input_tokens, output_tokens) VALUES ($1::uuid, 'test', $2, 1000, 500)`,
		taskID, model); err != nil {
		t.Fatalf("insert usage: %v", err)
	}

	runMmxWorkerUntilScored(t, []string{taskID})

	var costModel string
	var cost *float64
	if err := testPool.QueryRow(context.Background(),
		`SELECT cost_model, cost_usd_est FROM mmx_run_score WHERE task_id = $1::uuid`, taskID).Scan(&costModel, &cost); err != nil {
		t.Fatalf("read score: %v", err)
	}
	// The regime is recorded, never the model name, and an hour_quota tier is
	// not priced from tokens, so cost stays NULL.
	if costModel != "hour_quota" {
		t.Fatalf("cost_model=%q, want hour_quota (regime, not model %q)", costModel, model)
	}
	if cost != nil {
		t.Fatalf("cost_usd_est=%v for unpriced hour_quota tier, want NULL", *cost)
	}
}

// skill-tool-usage reports each loaded skill by name, not only tool keys.
func TestMmxSkillToolUsage_PerSkillNames(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx stage3 skill names")
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"skills_loaded_names": []string{"alpha-skill", "beta-skill"},
		"tools_used_json":     testutil.Raw(`'{"Bash": 2}'::jsonb`),
	})
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"skills_loaded_names": []string{"alpha-skill"},
	})

	var resp struct {
		Usage []struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
			Runs int64  `json:"runs"`
		} `json:"usage"`
	}
	getMmxMetrics(t, testHandler.skillToolUsage, testUserID, "", &resp)

	got := map[string]int64{}
	for _, row := range resp.Usage {
		if row.Kind == "skill" {
			got[row.Name] = row.Runs
		}
	}
	if got["alpha-skill"] < 2 || got["beta-skill"] < 1 {
		t.Fatalf("per-skill runs = %v; want alpha-skill >= 2 and beta-skill >= 1", got)
	}
}
