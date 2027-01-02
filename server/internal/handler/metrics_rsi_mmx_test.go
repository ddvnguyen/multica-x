package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// createIssueForMmxIntake creates an issue in the test workspace and registers
// cleanup for its intake and run-score rows.
func createIssueForMmxIntake(t *testing.T, title string) string {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("POST", "/api/issues?workspace_id="+testWorkspaceID, map[string]any{
		"title":  title,
		"status": "todo",
	})
	testHandler.CreateIssue(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateIssue: expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var issue IssueResponse
	json.NewDecoder(w.Body).Decode(&issue)
	t.Cleanup(func() {
		ctx := context.Background()
		testPool.Exec(ctx, `DELETE FROM mmx_task_intake WHERE issue_id = $1`, issue.ID)
		testPool.Exec(ctx, `DELETE FROM mmx_run_score WHERE issue_id = $1`, issue.ID)
		testPool.Exec(ctx, testutil.DeleteIssueByID, issue.ID)
	})
	return issue.ID
}

// putMmxIntake calls the intake PUT handler directly for the given issue.
func putMmxIntake(t *testing.T, issueID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := newRequest("PUT", "/api/issues/"+issueID+"/intake?workspace_id="+testWorkspaceID, body)
	req = withURLParam(req, "issueId", issueID)
	testHandler.putMmxTaskIntake(w, req)
	return w
}

func TestPutMmxTaskIntake_RejectsUnknownTier(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake unknown tier")
	w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C9"})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for complexity_tier C9, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPutMmxTaskIntake_RejectsOutOfRangeComplexity(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake out of range complexity")
	w := putMmxIntake(t, issueID, map[string]any{"complexity": 7})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for complexity 7, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPutMmxTaskIntake_LockedIntakeReturns409(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx intake locked conflict")
	// A manual PUT saves unlocked (M-1279): it never stamps locked_at itself.
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("first PUT: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C3"}); w.Code != http.StatusOK {
		t.Fatalf("second PUT before lock: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	// The in_progress hook locks the row; a later write must not overwrite it.
	if _, err := testPool.Exec(context.Background(), `UPDATE mmx_task_intake SET locked_at = now() WHERE issue_id = $1`, issueID); err != nil {
		t.Fatalf("lock intake: %v", err)
	}
	w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C4"})
	if w.Code != http.StatusConflict {
		t.Fatalf("second PUT on locked intake: expected 409, got %d: %s", w.Code, w.Body.String())
	}
}

func TestListMmxRunScores_NonUUIDIssueIDDoesNotPanic(t *testing.T) {
	w := httptest.NewRecorder()
	req := newRequest("GET", "/api/workspaces/"+testWorkspaceID+"/metrics/run-scores?issue_id=NO-SUCH-1", nil)
	req = withURLParam(req, "id", testWorkspaceID)
	testHandler.listMmxRunScores(w, req)
	if w.Code == http.StatusInternalServerError {
		t.Fatalf("non-UUID issue_id must not 500, got %d: %s", w.Code, w.Body.String())
	}
}

func insertMmxRunScore(t *testing.T, issueID, tier string, extra testutil.Cols) string {
	t.Helper()
	taskID := uuid.NewString()
	cols := testutil.Cols{"task_id": taskID, "issue_id": issueID, "workspace_id": testWorkspaceID, "complexity_tier": tier}
	for k, v := range extra {
		cols[k] = v
	}
	dbfx.Insert(t, "mmx_run_score", cols)
	return taskID
}

func getMmxMetrics(t *testing.T, h http.HandlerFunc, userID, query string, out any) {
	t.Helper()
	req := newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/metrics?"+query, nil)
	req = withURLParam(asUser(req, userID), "id", testWorkspaceID)
	testutil.Call(t, h, req).Want(http.StatusOK).JSON(out)
}

type mmxRunScoreList struct {
	RunScores []struct {
		TaskID    string         `json:"task_id"`
		ToolsUsed map[string]int `json:"tools_used_json"`
	} `json:"run_scores"`
}

func (l mmxRunScoreList) taskIDs() []string {
	ids := []string{}
	for _, row := range l.RunScores {
		ids = append(ids, row.TaskID)
	}
	slices.Sort(ids)
	return ids
}

func TestMmxMetrics_HidePrivateProjectsAndFilterBatches(t *testing.T) {
	f := newPrivateProjectFixture(t)
	secret := insertMmxRunScore(t, f.secretIssue, f.marker, testutil.Cols{"tools_used_json": testutil.Raw(`'{"mmx-secret-tool":1}'::jsonb`)})
	public := insertMmxRunScore(t, f.publicIssue, f.marker, testutil.Cols{"tools_used_json": testutil.Raw(`'{"mmx-public-tool":2}'::jsonb`)})

	for userID, want := range map[string][]string{f.insider: {secret, public}, f.outsider: {public}} {
		slices.Sort(want)
		var list mmxRunScoreList
		getMmxMetrics(t, testHandler.listMmxRunScores, userID, "complexity="+f.marker, &list)
		if got := list.taskIDs(); !slices.Equal(got, want) {
			t.Errorf("run-scores for %s = %v, want %v", userID, got, want)
		}

		var rollup struct {
			TotalRuns int `json:"total_runs"`
		}
		getMmxMetrics(t, testHandler.rsiRollup, userID, "", &rollup)
		if rollup.TotalRuns != len(want) {
			t.Errorf("rollup total_runs for %s = %d, want %d", userID, rollup.TotalRuns, len(want))
		}

		var usage struct {
			Usage []struct {
				Name string `json:"name"`
			} `json:"usage"`
		}
		getMmxMetrics(t, testHandler.skillToolUsage, userID, "", &usage)
		sawSecret := false
		for _, row := range usage.Usage {
			sawSecret = sawSecret || row.Name == "mmx-secret-tool"
		}
		if sawSecret != (userID == f.insider) {
			t.Errorf("skill-tool-usage for %s shows secret tool = %v", userID, sawSecret)
		}
	}

	for _, query := range []string{"task_ids=" + public, "issue_ids=" + f.publicIssue} {
		var list mmxRunScoreList
		getMmxMetrics(t, testHandler.listMmxRunScores, f.insider, query+"&summary_only=false", &list)
		if got := list.taskIDs(); !slices.Equal(got, []string{public}) {
			t.Fatalf("run-scores %s = %v, want %v", query, got, []string{public})
		}
		if got := list.RunScores[0].ToolsUsed["mmx-public-tool"]; got != 2 {
			t.Errorf("tools_used_json = %v, want a JSON object", list.RunScores[0].ToolsUsed)
		}
	}
}

func TestRsiRollup_AveragesWeightByAgentRuns(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx rollup weighting")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"raw_score": 100})
	for range 3 {
		insertMmxRunScore(t, issueID, "C1", testutil.Cols{"infra_failure": true})
	}
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{"raw_score": 50})

	var rollup struct {
		AvgRawScore *float64 `json:"avg_raw_score"`
		AvgModelAdj *float64 `json:"avg_model_adj"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &rollup)
	if rollup.AvgRawScore == nil || *rollup.AvgRawScore != 75 {
		t.Fatalf("avg_raw_score = %v, want 75", rollup.AvgRawScore)
	}
	if rollup.AvgModelAdj != nil {
		t.Fatalf("avg_model_adj = %v, want nil for uncalibrated runs", *rollup.AvgModelAdj)
	}
}

func TestRsiRollup_PreservesNullAveragesAndWeightsOnlyScoredRuns(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx rollup null preservation")
	// C1: 1 scored run, 1 cancelled run (NULL raw_score, not infra), 2 infra failures.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"raw_score": 100})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"outcome_class": "cancelled"})
	for range 2 {
		insertMmxRunScore(t, issueID, "C1", testutil.Cols{"infra_failure": true})
	}
	// C2: 1 scored run, uncalibrated model_adj_score (NULL).
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{"raw_score": 50})
	// C3: only cancelled runs (zero scored runs).
	insertMmxRunScore(t, issueID, "C3", testutil.Cols{"outcome_class": "cancelled"})
	insertMmxRunScore(t, issueID, "C3", testutil.Cols{"outcome_class": "cancelled"})

	var rollup struct {
		TotalRuns     int64    `json:"total_runs"`
		InfraFailures int64    `json:"infra_failures"`
		AgentRuns     int64    `json:"agent_runs"`
		AvgRawScore   *float64 `json:"avg_raw_score"`
		AvgModelAdj   *float64 `json:"avg_model_adj"`
		ByComplexity  []struct {
			ComplexityTier string   `json:"complexity_tier"`
			TotalRuns      int64    `json:"total_runs"`
			InfraFailures  int64    `json:"infra_failures"`
			AgentRuns      int64    `json:"agent_runs"`
			AvgRawScore    *float64 `json:"avg_raw_score"`
			AvgModelAdj    *float64 `json:"avg_model_adj"`
		} `json:"by_complexity"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &rollup)

	if rollup.TotalRuns != 7 || rollup.InfraFailures != 2 || rollup.AgentRuns != 5 {
		t.Fatalf("counts = (total=%d infra=%d agent=%d), want (7, 2, 5)", rollup.TotalRuns, rollup.InfraFailures, rollup.AgentRuns)
	}
	if rollup.AvgRawScore == nil || *rollup.AvgRawScore != 75 {
		t.Fatalf("top-level avg_raw_score = %v, want 75", rollup.AvgRawScore)
	}
	if rollup.AvgModelAdj != nil {
		t.Fatalf("top-level avg_model_adj = %v, want nil", *rollup.AvgModelAdj)
	}

	byTier := map[string]struct {
		raw *float64
		adj *float64
	}{}
	for _, b := range rollup.ByComplexity {
		byTier[b.ComplexityTier] = struct {
			raw *float64
			adj *float64
		}{raw: b.AvgRawScore, adj: b.AvgModelAdj}
	}
	if byTier["C1"].raw == nil || *byTier["C1"].raw != 100 || byTier["C1"].adj != nil {
		t.Errorf("C1 bucket = (raw=%v adj=%v), want (100, nil)", byTier["C1"].raw, byTier["C1"].adj)
	}
	if byTier["C2"].raw == nil || *byTier["C2"].raw != 50 || byTier["C2"].adj != nil {
		t.Errorf("C2 bucket = (raw=%v adj=%v), want (50, nil)", byTier["C2"].raw, byTier["C2"].adj)
	}
	if byTier["C3"].raw != nil || byTier["C3"].adj != nil {
		t.Errorf("C3 bucket = (raw=%v adj=%v), want (nil, nil)", byTier["C3"].raw, byTier["C3"].adj)
	}
}

func TestRsiRollup_AllUnscoredReturnsNull(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx rollup all unscored")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"outcome_class": "cancelled"})
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{"infra_failure": true})

	var rollup struct {
		TotalRuns     int64    `json:"total_runs"`
		InfraFailures int64    `json:"infra_failures"`
		AgentRuns     int64    `json:"agent_runs"`
		AvgRawScore   *float64 `json:"avg_raw_score"`
		AvgModelAdj   *float64 `json:"avg_model_adj"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &rollup)
	if rollup.TotalRuns != 2 || rollup.InfraFailures != 1 || rollup.AgentRuns != 1 {
		t.Fatalf("counts = (total=%d infra=%d agent=%d), want (2, 1, 1)", rollup.TotalRuns, rollup.InfraFailures, rollup.AgentRuns)
	}
	if rollup.AvgRawScore != nil || rollup.AvgModelAdj != nil {
		t.Fatalf("averages = (raw=%v adj=%v), want (nil, nil)", rollup.AvgRawScore, rollup.AvgModelAdj)
	}
}

func TestRsiRollup_MixedModelAdjWeightsOnlyCalibratedRuns(t *testing.T) {
	issueID := createIssueForMmxIntake(t, "mmx rollup mixed model_adj")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"raw_score": 80, "model_adj_score": 90})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"raw_score": 60})
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{"raw_score": 40})

	var rollup struct {
		AvgRawScore *float64 `json:"avg_raw_score"`
		AvgModelAdj *float64 `json:"avg_model_adj"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &rollup)
	if rollup.AvgRawScore == nil || *rollup.AvgRawScore != 60 {
		t.Fatalf("avg_raw_score = %v, want 60", rollup.AvgRawScore)
	}
	if rollup.AvgModelAdj == nil || *rollup.AvgModelAdj != 90 {
		t.Fatalf("avg_model_adj = %v, want 90", rollup.AvgModelAdj)
	}
}

func TestPutMmxTaskIntake_CrossWorkspaceReturns404(t *testing.T) {
	foreignIssue := seedIssueForAvatarTest(t, seedForeignWorkspace(t))
	w := putMmxIntake(t, foreignIssue, map[string]any{"complexity_tier": "C2"})
	if w.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for a foreign-workspace issue, got %d: %s", w.Code, w.Body.String())
	}
}

func TestParseMmxMetricsWindow_Bounds(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// Default lookback succeeds.
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if _, _, err := parseMmxMetricsWindow(req, 24*time.Hour); err != nil {
		t.Fatalf("default window failed: %v", err)
	}

	// Explicit 90-day window succeeds.
	q := url.Values{
		"since": {now.Add(-90 * 24 * time.Hour).Format(time.RFC3339)},
		"until": {now.Format(time.RFC3339)},
	}
	req = httptest.NewRequest(http.MethodGet, "/metrics?"+q.Encode(), nil)
	if _, _, err := parseMmxMetricsWindow(req, 24*time.Hour); err != nil {
		t.Fatalf("90-day window failed: %v", err)
	}

	// Window wider than 90 days is rejected.
	q = url.Values{
		"since": {now.Add(-91 * 24 * time.Hour).Format(time.RFC3339)},
		"until": {now.Format(time.RFC3339)},
	}
	req = httptest.NewRequest(http.MethodGet, "/metrics?"+q.Encode(), nil)
	if _, _, err := parseMmxMetricsWindow(req, 24*time.Hour); err == nil || !strings.Contains(err.Error(), "90 days") {
		t.Fatalf("expected 90-day error, got %v", err)
	}

	// Open-ended window starting >90 days ago is rejected.
	q = url.Values{
		"since": {now.Add(-91 * 24 * time.Hour).Format(time.RFC3339)},
	}
	req = httptest.NewRequest(http.MethodGet, "/metrics?"+q.Encode(), nil)
	if _, _, err := parseMmxMetricsWindow(req, 24*time.Hour); err == nil || !strings.Contains(err.Error(), "90 days") {
		t.Fatalf("expected open-ended 90-day error, got %v", err)
	}

	// Reversed window is rejected.
	q = url.Values{
		"since": {now.Format(time.RFC3339)},
		"until": {now.Add(-time.Hour).Format(time.RFC3339)},
	}
	req = httptest.NewRequest(http.MethodGet, "/metrics?"+q.Encode(), nil)
	if _, _, err := parseMmxMetricsWindow(req, 24*time.Hour); err == nil || !strings.Contains(err.Error(), "after since") {
		t.Fatalf("expected reversed window error, got %v", err)
	}
}

func TestRsiRollupAndSkillToolUsage_RejectWindowOver90Days(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	now := time.Now().UTC().Truncate(time.Second)
	tooWide := "since=" + url.QueryEscape(now.Add(-91*24*time.Hour).Format(time.RFC3339)) +
		"&until=" + url.QueryEscape(now.Format(time.RFC3339))

	for name, h := range map[string]http.HandlerFunc{
		"rsiRollup":      testHandler.rsiRollup,
		"skillToolUsage": testHandler.skillToolUsage,
	} {
		req := newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/metrics?"+tooWide, nil)
		req = withURLParam(asUser(req, testUserID), "id", testWorkspaceID)
		w := httptest.NewRecorder()
		h(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s wide window: got %d (%s), want 400", name, w.Code, w.Body.String())
		}
	}
}

func TestListMmxRunScores_SummaryOnlyDispatch(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx run scores summary_only dispatch")
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"agent_role":             "engineer",
		"raw_score":              75,
		"tools_used_json":        testutil.Raw(`'{"Bash":3}'::jsonb`),
		"identity_behavior_json": testutil.Raw(`'{"ok":true}'::jsonb`),
		"total_tool_calls":       3,
		"tool_error_rate":        0.0,
		"skills_injected":        2,
		"skills_loaded":          1,
		"context_manifest_json":  testutil.Raw(`'{"sources":[{"kind":"skill","name":"x"}]}'::jsonb`),
	})

	detailKeys := []string{"tools_used_json", "identity_behavior_json", "total_tool_calls", "tool_error_rate", "skills_injected", "skills_loaded"}

	var summary struct {
		RunScores []map[string]any `json:"run_scores"`
	}
	getMmxMetrics(t, testHandler.listMmxRunScores, testUserID, "issue_id="+issueID, &summary)
	if len(summary.RunScores) != 1 {
		t.Fatalf("summary len = %d, want 1", len(summary.RunScores))
	}
	for _, k := range detailKeys {
		if _, exists := summary.RunScores[0][k]; exists {
			t.Errorf("default summary_only=true leaked detail key %q", k)
		}
	}
	if _, exists := summary.RunScores[0]["context_manifest_json"]; exists {
		t.Errorf("default summary_only=true leaked context_manifest_json")
	}

	var detail struct {
		RunScores []map[string]any `json:"run_scores"`
	}
	getMmxMetrics(t, testHandler.listMmxRunScores, testUserID, "issue_id="+issueID+"&summary_only=false", &detail)
	if len(detail.RunScores) != 1 {
		t.Fatalf("detail len = %d, want 1", len(detail.RunScores))
	}
	for _, k := range detailKeys {
		if _, exists := detail.RunScores[0][k]; !exists {
			t.Errorf("summary_only=false missing detail key %q", k)
		}
	}
	if _, exists := detail.RunScores[0]["context_manifest_json"]; exists {
		t.Errorf("summary_only=false leaked context_manifest_json")
	}
}

func TestRsiRollup_SummaryViewReturnsPruneSet(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup summary prune_set")
	receipt := `{"sources":[{"kind":"skill","name":"unused-skill"},{"kind":"skill","name":"used-skill"}],"mcp_servers":["unused-mcp","used-mcp"]}`
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       service.MmxScoringVersion,
		"context_manifest_json": mmxJSONB(receipt),
		"skills_loaded_names":   []string{"used-skill"},
		"mcp_servers_used":      []string{"used-mcp"},
	})
	legacy := `{"sources":[{"kind":"skill","name":"legacy-unused-skill"}],"mcp_servers":["legacy-unused-mcp"]}`
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       service.MmxScoringVersion - 1,
		"context_manifest_json": mmxJSONB(legacy),
		"skills_loaded_names":   []string{},
		"mcp_servers_used":      []string{},
	})

	var summary struct {
		PruneSet []struct {
			Kind         string `json:"kind"`
			Name         string `json:"name"`
			AgentRole    string `json:"agent_role"`
			InjectedRuns int64  `json:"injected_runs"`
			LoadedRuns   int64  `json:"loaded_runs"`
			AttachedRuns int64  `json:"attached_runs"`
			UsedRuns     int64  `json:"used_runs"`
		} `json:"prune_set"`
	}
	// Empty query exercises the default view=summary path.
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &summary)
	if len(summary.PruneSet) == 0 {
		t.Fatalf("default summary view returned empty prune_set")
	}
	found := map[string]bool{}
	for _, entry := range summary.PruneSet {
		found[entry.Kind+":"+entry.Name] = true
		if entry.Name == "legacy-unused-skill" || entry.Name == "legacy-unused-mcp" {
			t.Errorf("legacy row leaked into summary prune_set: %+v", entry)
		}
	}
	for _, want := range []string{"skill:unused-skill", "mcp:unused-mcp"} {
		if !found[want] {
			t.Errorf("summary prune_set missing %q; got %+v", want, summary.PruneSet)
		}
	}
}
