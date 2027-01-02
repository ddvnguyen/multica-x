package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

func mmxJSONB(s string) testutil.Raw {
	return testutil.Raw("'" + strings.ReplaceAll(s, "'", "''") + "'::jsonb")
}

type rollupMetricTest struct {
	Sum float64 `json:"sum"`
	N   int64   `json:"n"`
}

type rollupSkillCount struct {
	Name         string `json:"name"`
	InjectedRuns int64  `json:"injected_runs"`
	LoadedRuns   int64  `json:"loaded_runs"`
}

type rollupMCPCount struct {
	Name         string `json:"name"`
	AttachedRuns int64  `json:"attached_runs"`
	UsedRuns     int64  `json:"used_runs"`
}

type rollupContextCell struct {
	ModelID           string           `json:"model_id"`
	AgentRole         string           `json:"agent_role"`
	InitContextBucket string           `json:"init_context_bucket"`
	L5TokensBucket    string           `json:"l5_tokens_bucket"`
	Lift              rollupMetricTest `json:"lift"`
}

type rollupContractCell struct {
	ComplexityTier    string           `json:"complexity_tier"`
	AgentRole         string           `json:"agent_role"`
	QualityBucket     string           `json:"quality_bucket"`
	TotalRuns         int64            `json:"total_runs"`
	RawScore          rollupMetricTest `json:"raw_score"`
	Lift              rollupMetricTest `json:"lift"`
	WorktimeRatio     rollupMetricTest `json:"worktime_ratio"`
	CostPerComplexity rollupMetricTest `json:"cost_per_complexity"`
	TurnsRatio        rollupMetricTest `json:"turns_ratio"`
	IdentityScore     rollupMetricTest `json:"identity_score"`
	FirstPassClean    rollupMetricTest `json:"first_pass_clean"`
}

func TestRsiRollupCells_SkillsAndMCPCountsFromReceipt(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup skill mcp counts")
	receipt := `{"sources":[{"kind":"skill","name":"skill-a"},{"kind":"skill","name":"skill-b"}],"mcp_servers":["mcp-x","mcp-y"]}`

	// Two observable v2 runs with a receipt.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       service.MmxScoringVersion,
		"context_manifest_json": mmxJSONB(receipt),
		"skills_loaded_names":   []string{"skill-a"},
		"mcp_servers_used":      []string{"mcp-x"},
	})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       service.MmxScoringVersion,
		"context_manifest_json": mmxJSONB(receipt),
		"skills_loaded_names":   []string{"skill-b"},
		"mcp_servers_used":      []string{"mcp-y", "mcp-z"},
	})
	// Legacy v1 run: excluded from skills/MCP counts and prune_set (M-1337).
	legacy := `{"sources":[{"kind":"skill","name":"skill-legacy"}],"mcp_servers":["mcp-legacy"]}`
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       1,
		"context_manifest_json": mmxJSONB(legacy),
		"skills_loaded_names":   []string{},
		"mcp_servers_used":      []string{"mcp-legacy"},
	})
	// No receipt: excluded from both numbers even though the loaded/used
	// columns are populated.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":          "engineer",
		"scoring_version":     service.MmxScoringVersion,
		"skills_loaded_names": []string{"skill-a"},
		"mcp_servers_used":    []string{"mcp-x"},
	})
	// Receipt present but the run columns are NULL (load unobservable):
	// excluded from both numbers entirely.
	unobservable := `{"sources":[{"kind":"skill","name":"skill-c"}],"mcp_servers":["mcp-unobservable"]}`
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":            "engineer",
		"scoring_version":       service.MmxScoringVersion,
		"context_manifest_json": mmxJSONB(unobservable),
	})

	var resp struct {
		SkillsByRole      map[string][]rollupSkillCount `json:"skills_by_role"`
		McpServersByRole  map[string][]rollupMCPCount   `json:"mcp_servers_by_role"`
		Skills            []map[string]any              `json:"skills"`
		McpServers        []map[string]any              `json:"mcp_servers"`
		Violations        map[string]mmxViolationStat   `json:"violations"`
		ViolationsMissing []map[string]any              `json:"violations_unsourced"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)

	skills := map[string]rollupSkillCount{}
	for _, s := range resp.SkillsByRole["engineer"] {
		skills[s.Name] = s
	}
	if got := skills["skill-a"]; got.InjectedRuns != 2 || got.LoadedRuns != 1 {
		t.Errorf("skill-a = %+v, want injected 2 loaded 1", got)
	}
	if got := skills["skill-b"]; got.InjectedRuns != 2 || got.LoadedRuns != 1 {
		t.Errorf("skill-b = %+v, want injected 2 loaded 1", got)
	}
	if _, ok := skills["skill-c"]; ok {
		t.Errorf("unobservable run leaked skill-c: %+v", skills)
	}
	if _, ok := skills["skill-legacy"]; ok {
		t.Errorf("legacy v1 run leaked skill-legacy: %+v", skills)
	}
	if len(skills) != 2 {
		t.Errorf("skills = %+v, want only skill-a and skill-b", skills)
	}

	mcps := map[string]rollupMCPCount{}
	for _, m := range resp.McpServersByRole["engineer"] {
		mcps[m.Name] = m
	}
	if got := mcps["mcp-x"]; got.AttachedRuns != 2 || got.UsedRuns != 1 {
		t.Errorf("mcp-x = %+v, want attached 2 used 1", got)
	}
	if got := mcps["mcp-y"]; got.AttachedRuns != 2 || got.UsedRuns != 1 {
		t.Errorf("mcp-y = %+v, want attached 2 used 1", got)
	}
	if got := mcps["mcp-z"]; got.AttachedRuns != 0 || got.UsedRuns != 1 {
		t.Errorf("mcp-z = %+v, want attached 0 used 1 (used but not attached)", got)
	}
	if _, ok := mcps["mcp-unobservable"]; ok {
		t.Errorf("unobservable run leaked mcp-unobservable: %+v", mcps)
	}
	if _, ok := mcps["mcp-legacy"]; ok {
		t.Errorf("legacy v1 run leaked mcp-legacy: %+v", mcps)
	}
	if len(resp.Skills) != 1 || len(resp.McpServers) != 1 {
		t.Errorf("list forms = skills %v mcp %v, want one role entry each", resp.Skills, resp.McpServers)
	}
}

func TestRsiRollupCells_NullsExcludedFromCountsAndUnknownContextBuckets(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup null metrics")

	// Run 1: all nullable metrics except raw_score and lift are NULL.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "model_quality": "60", "model_id": "model-1",
		"raw_score": 60, "harness_lift": 10,
	})
	// Run 2: observable digest/context, no score or lift.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "model_quality": "60", "model_id": "model-1",
		"digest_bypass_ok": true, "init_context_tokens": 100, "effective_tokens": 200,
		"worktime_ratio": 2.0,
	})
	// Run 3: measured zero tokens stay in the "0" bucket, not "unknown".
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "model_quality": "60", "model_id": "model-1",
		"raw_score": 80, "digest_bypass_ok": false,
		"init_context_tokens": 0, "effective_tokens": 0,
	})

	var resp struct {
		Cells        []rollupContractCell `json:"cells"`
		ContextCells []rollupContextCell  `json:"context_cells"`
		DigestBypass rollupMetricTest     `json:"digest_bypass"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)

	var cell *rollupContractCell
	for i := range resp.Cells {
		if resp.Cells[i].ComplexityTier == "C1" && resp.Cells[i].AgentRole == "engineer" && resp.Cells[i].QualityBucket == "mid" {
			cell = &resp.Cells[i]
		}
	}
	if cell == nil {
		t.Fatalf("missing C1/engineer/mid cell in %+v", resp.Cells)
	}
	if cell.RawScore.Sum != 140 || cell.RawScore.N != 2 {
		t.Errorf("raw_score = %+v, want {140,2} (NULL excluded)", cell.RawScore)
	}
	if cell.Lift.Sum != 10 || cell.Lift.N != 1 {
		t.Errorf("lift = %+v, want {10,1} (NULL excluded)", cell.Lift)
	}
	if cell.WorktimeRatio.Sum != 2 || cell.WorktimeRatio.N != 1 {
		t.Errorf("worktime_ratio = %+v, want {2,1} (NULL excluded)", cell.WorktimeRatio)
	}
	if resp.DigestBypass.Sum != 1 || resp.DigestBypass.N != 2 {
		t.Errorf("digest_bypass = %+v, want {1,2} (NULL excluded)", resp.DigestBypass)
	}

	ctxByKey := map[string]rollupContextCell{}
	for _, c := range resp.ContextCells {
		ctxByKey[c.InitContextBucket+"/"+c.L5TokensBucket] = c
	}
	unknown, ok := ctxByKey["unknown/unknown"]
	if !ok {
		t.Fatalf("missing unknown/unknown context cell in %+v", resp.ContextCells)
	}
	if unknown.Lift.Sum != 10 || unknown.Lift.N != 1 {
		t.Errorf("unknown context lift = %+v, want {10,1}", unknown.Lift)
	}
	if _, ok := ctxByKey["0/0"]; !ok {
		t.Errorf("missing measured-zero 0/0 context cell in %+v", resp.ContextCells)
	}
	if zero := ctxByKey["0/0"]; zero.Lift.N != 0 {
		t.Errorf("0/0 context lift = %+v, want n=0", zero.Lift)
	}
	if _, ok := ctxByKey["1-4k/1-100k"]; !ok {
		t.Errorf("missing 1-4k/1-100k context cell in %+v", resp.ContextCells)
	}
}

func TestRsiRollup_ViolationsDerivedFromActivityLog(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ts := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	c1 := createIssueForMmxIntake(t, "mmx violations C1")
	c2 := createIssueForMmxIntake(t, "mmx violations C2")
	if w := putMmxIntake(t, c1, map[string]any{"complexity_tier": "C1"}); w.Code != http.StatusOK {
		t.Fatalf("intake C1: %d %s", w.Code, w.Body.String())
	}
	if w := putMmxIntake(t, c2, map[string]any{"complexity_tier": "C2"}); w.Code != http.StatusOK {
		t.Fatalf("intake C2: %d %s", w.Code, w.Body.String())
	}
	engineer := dbfx.Agent(t, "violations engineer", testRuntimeID, testutil.Cols{"role": "engineer"})
	architect := dbfx.Agent(t, "violations architect", testRuntimeID, testutil.Cols{"role": "architect"})
	reviewer := dbfx.Agent(t, "violations reviewer", testRuntimeID, testutil.Cols{"role": "reviewer"})

	addActivity := func(issueID, actorType, actorID, action, details string) {
		t.Helper()
		dbfx.Insert(t, "activity_log", testutil.Cols{
			"workspace_id": testWorkspaceID,
			"issue_id":     issueID,
			"actor_type":   actorType,
			"actor_id":     actorID,
			"action":       action,
			"details":      mmxJSONB(details),
			"created_at":   ts,
		})
	}
	assignToAgent := func(from, to string) string {
		return fmt.Sprintf(`{"from_type":"agent","from_id":"%s","to_type":"agent","to_id":"%s"}`, from, to)
	}
	assignToMember := func(from, to string) string {
		return fmt.Sprintf(`{"from_type":"agent","from_id":"%s","to_type":"member","to_id":"%s"}`, from, to)
	}

	// role_drift: Engineer sets done. Architect done is evaluated, not counted.
	addActivity(c1, "agent", engineer, "status_changed", `{"from":"in_review","to":"done"}`)
	addActivity(c1, "agent", architect, "status_changed", `{"from":"in_review","to":"done"}`)
	// Not a done event: not a candidate for this tag.
	addActivity(c1, "agent", engineer, "status_changed", `{"from":"todo","to":"in_review"}`)

	// unnecessary_handoff: Architect/Claude Arc assigns a C1 card to an Engineer.
	addActivity(c1, "agent", architect, "assignee_changed", assignToAgent(architect, engineer))
	// Not C1: evaluated, not counted.
	addActivity(c2, "agent", architect, "assignee_changed", assignToAgent(architect, engineer))
	// Actor is not an Architect: evaluated, not counted.
	addActivity(c1, "agent", engineer, "assignee_changed", assignToAgent(architect, engineer))
	// Target is not an Engineer: evaluated, not counted.
	addActivity(c1, "agent", architect, "assignee_changed", assignToMember(architect, testUserID))
	// Reviewer actor: evaluated, not counted.
	addActivity(c1, "agent", reviewer, "assignee_changed", assignToAgent(architect, engineer))
	// Member actor: not an agent event, excluded from checked.
	addActivity(c1, "member", testUserID, "assignee_changed", assignToAgent(architect, engineer))

	query := "view=cells&since=" + url.QueryEscape(ts.Add(-time.Minute).Format(time.RFC3339)) +
		"&until=" + url.QueryEscape(ts.Add(time.Minute).Format(time.RFC3339))
	var cellsResp struct {
		Violations map[string]mmxViolationStat `json:"violations"`
		Unsourced  []map[string]any            `json:"violations_unsourced"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, query, &cellsResp)

	if got := cellsResp.Violations["role_drift"]; got.Count != 1 || got.Checked != 2 {
		t.Errorf("role_drift = %+v, want {count:1 checked:2}", got)
	}
	if got := cellsResp.Violations["unnecessary_handoff"]; got.Count != 1 || got.Checked != 5 {
		t.Errorf("unnecessary_handoff = %+v, want {count:1 checked:5}", got)
	}
	unsourcedTags := map[string]bool{}
	for _, u := range cellsResp.Unsourced {
		if tag, _ := u["tag"].(string); tag != "" {
			unsourcedTags[tag] = true
		}
		if reason, _ := u["reason"].(string); reason == "" {
			t.Errorf("violations_unsourced entry has no reason: %+v", u)
		}
	}
	if !unsourcedTags["role_drift"] || !unsourcedTags["unverified_claim"] {
		t.Errorf("violations_unsourced = %+v, want role_drift orchestrator push/PR and unverified_claim", cellsResp.Unsourced)
	}

	var summaryResp struct {
		Violations map[string]mmxViolationStat `json:"violations"`
		Unsourced  []map[string]any            `json:"violations_unsourced"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, query, &summaryResp)
	if got := summaryResp.Violations["role_drift"]; got.Count != 1 || got.Checked != 2 {
		t.Errorf("summary role_drift = %+v, want {count:1 checked:2}", got)
	}
	if got := summaryResp.Violations["unnecessary_handoff"]; got.Count != 1 || got.Checked != 5 {
		t.Errorf("summary unnecessary_handoff = %+v, want {count:1 checked:5}", got)
	}
	if len(summaryResp.Unsourced) == 0 {
		t.Errorf("summary violations_unsourced is empty")
	}
}

func TestRsiRollupCells_ActiveWipHidesPrivateProjects(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	f := newPrivateProjectFixture(t)
	agentID := dbfx.Agent(t, "wip reviewer agent", testRuntimeID, testutil.Cols{"role": "reviewer"})
	dbfx.Task(t, agentID, testutil.Cols{"issue_id": f.secretIssue, "status": "running", "runtime_id": testRuntimeID})
	dbfx.Task(t, agentID, testutil.Cols{"issue_id": f.publicIssue, "status": "queued", "runtime_id": testRuntimeID})

	wip := func(userID string) int64 {
		t.Helper()
		var resp struct {
			ActiveWipByRole map[string]int64 `json:"active_wip_by_role"`
		}
		getMmxMetrics(t, testHandler.rsiRollup, userID, "view=cells", &resp)
		return resp.ActiveWipByRole["reviewer"]
	}
	if got := wip(f.outsider); got != 1 {
		t.Errorf("outsider active WIP = %d, want 1 (public task only)", got)
	}
	if got := wip(f.insider); got != 2 {
		t.Errorf("insider active WIP = %d, want 2 (public + private project)", got)
	}
}

func TestRsiRollupSummary_StaysUnder4KBWithContractFields(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup summary contract fields")
	if w := putMmxIntake(t, issueID, map[string]any{"complexity_tier": "C1"}); w.Code != http.StatusOK {
		t.Fatalf("intake C1: %d %s", w.Code, w.Body.String())
	}
	engineer := dbfx.Agent(t, "summary contract engineer", testRuntimeID, testutil.Cols{"role": "engineer"})
	architect := dbfx.Agent(t, "summary contract architect", testRuntimeID, testutil.Cols{"role": "architect"})
	receipt := `{"sources":[{"kind":"skill","name":"skill-summary"}],"mcp_servers":["mcp-summary"]}`
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":            "engineer",
		"model_id":              "model-summary",
		"model_quality":         "60",
		"raw_score":             60,
		"harness_lift":          5,
		"digest_bypass_ok":      true,
		"init_context_tokens":   1000,
		"effective_tokens":      5000,
		"context_manifest_json": mmxJSONB(receipt),
		"skills_loaded_names":   []string{"skill-summary"},
		"mcp_servers_used":      []string{"mcp-summary"},
	})
	dbfx.Insert(t, "activity_log", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"issue_id":     issueID,
		"actor_type":   "agent",
		"actor_id":     engineer,
		"action":       "status_changed",
		"details":      mmxJSONB(`{"from":"in_review","to":"done"}`),
	})
	dbfx.Insert(t, "activity_log", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"issue_id":     issueID,
		"actor_type":   "agent",
		"actor_id":     architect,
		"action":       "assignee_changed",
		"details":      mmxJSONB(fmt.Sprintf(`{"from_type":"agent","from_id":"%s","to_type":"agent","to_id":"%s"}`, architect, engineer)),
	})
	dbfx.Task(t, engineer, testutil.Cols{"issue_id": issueID, "status": "running", "runtime_id": testRuntimeID})

	code, body := rawRollupBody(t, testUserID, "")
	if code != http.StatusOK {
		t.Fatalf("summary: %d %s", code, body)
	}
	if n := len(body); n > 4096 {
		t.Fatalf("summary is %d bytes, budget is 4096", n)
	}
	var resp struct {
		TotalRuns        int64                       `json:"total_runs"`
		Violations       map[string]mmxViolationStat `json:"violations"`
		Unsourced        []map[string]any            `json:"violations_unsourced"`
		DigestBypassRate float64                     `json:"digest_bypass_rate"`
		ActiveWipByRole  map[string]int64            `json:"active_wip_by_role"`
		BottomRuns       []map[string]any            `json:"bottom_runs"`
		L0InfraFailRate  float64                     `json:"l0_infra_fail_rate"`
		L0AgentFailRate  float64                     `json:"l0_agent_fail_rate"`
		RolesOmitted     int                         `json:"roles_omitted"`
		ByRole           []map[string]any            `json:"by_role"`
		ByComplexity     []map[string]any            `json:"by_complexity"`
		ByQuality        []map[string]any            `json:"by_quality"`
		AvgAdjustedScore *float64                    `json:"avg_adjusted_score"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode summary: %v", err)
	}
	if resp.TotalRuns < 1 || len(resp.ByRole) == 0 || len(resp.ByComplexity) == 0 || len(resp.ByQuality) == 0 {
		t.Errorf("summary strata not populated: total=%d roles=%d tiers=%d quality=%d",
			resp.TotalRuns, len(resp.ByRole), len(resp.ByComplexity), len(resp.ByQuality))
	}
	if got := resp.Violations["role_drift"]; got.Count < 1 || got.Checked < 1 {
		t.Errorf("summary role_drift = %+v, want count>=1 checked>=1", got)
	}
	if got := resp.Violations["unnecessary_handoff"]; got.Count < 1 || got.Checked < 1 {
		t.Errorf("summary unnecessary_handoff = %+v, want count>=1 checked>=1", got)
	}
	if len(resp.Unsourced) == 0 {
		t.Errorf("summary violations_unsourced is empty")
	}
	if resp.DigestBypassRate <= 0 {
		t.Errorf("summary digest_bypass_rate = %v, want > 0", resp.DigestBypassRate)
	}
	if resp.ActiveWipByRole["engineer"] < 1 {
		t.Errorf("summary active_wip_by_role = %+v, want engineer >= 1", resp.ActiveWipByRole)
	}
	if len(resp.BottomRuns) == 0 {
		t.Errorf("summary bottom_runs is empty")
	}
	if resp.AvgAdjustedScore == nil {
		t.Errorf("summary avg_adjusted_score is nil, want the scored row's value")
	}
}

func TestRsiRollupCells_FractionalMetricsKeptAsFloat(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup fractional metrics")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "model_quality": "60",
		"worktime_ratio": 1.25, "cost_per_complexity": 0.125, "turns_ratio": 2.25,
	})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "model_quality": "60",
		"worktime_ratio": 1.75, "cost_per_complexity": 0.375, "turns_ratio": 2.75,
	})

	var resp struct {
		Cells []rollupContractCell `json:"cells"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)
	var cell *rollupContractCell
	for i := range resp.Cells {
		if resp.Cells[i].ComplexityTier == "C1" && resp.Cells[i].AgentRole == "engineer" && resp.Cells[i].QualityBucket == "mid" {
			cell = &resp.Cells[i]
		}
	}
	if cell == nil {
		t.Fatalf("missing C1/engineer/mid cell in %+v", resp.Cells)
	}
	if cell.WorktimeRatio.Sum != 3.0 || cell.WorktimeRatio.N != 2 {
		t.Errorf("worktime_ratio = %+v, want {3.0,2} (fractional, not rounded)", cell.WorktimeRatio)
	}
	if cell.CostPerComplexity.Sum != 0.5 || cell.CostPerComplexity.N != 2 {
		t.Errorf("cost_per_complexity = %+v, want {0.5,2} (fractional, not rounded)", cell.CostPerComplexity)
	}
	if cell.TurnsRatio.Sum != 5.0 || cell.TurnsRatio.N != 2 {
		t.Errorf("turns_ratio = %+v, want {5.0,2} (fractional, not rounded)", cell.TurnsRatio)
	}
}

func TestRsiRollupCells_ScoringVersionsForWindow(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup scoring versions")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "scoring_version": 1})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "scoring_version": 2})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "scoring_version": 1})
	// NULL scoring_version (unscored row) is not a version.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer"})

	var resp struct {
		ScoringVersions []int `json:"scoring_versions"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)
	if len(resp.ScoringVersions) != 2 || resp.ScoringVersions[0] != 1 || resp.ScoringVersions[1] != 2 {
		t.Errorf("scoring_versions = %v, want [1 2]", resp.ScoringVersions)
	}
}

func TestRsiRollupCells_InfraFailuresExcludedFromEfficiencyAndQuality(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ts := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	issueID := createIssueForMmxIntake(t, "mmx rollup infra exclusion")
	// Non-infra run: included in all efficiency and quality cell metrics.
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"agent_role":          "engineer",
		"model_quality":       "60",
		"model_id":            "model-infra-test",
		"created_at":          ts,
		"infra_failure":       false,
		"raw_score":           70,
		"harness_lift":        10,
		"worktime_ratio":      0.5,
		"cost_per_complexity": 0.25,
		"turns_ratio":         2.0,
		"identity_score":      90,
		"ci_first_pass":       true,
		"init_context_tokens": 500,
		"effective_tokens":    1000,
	})
	// Infra-failure run with populated efficiency/quality columns: must be excluded from all of them.
	insertMmxRunScore(t, issueID, "C2", testutil.Cols{
		"agent_role":          "engineer",
		"model_quality":       "60",
		"model_id":            "model-infra-test",
		"created_at":          ts,
		"infra_failure":       true,
		"raw_score":           10,
		"harness_lift":        -50,
		"worktime_ratio":      9.5,
		"cost_per_complexity": 9.75,
		"turns_ratio":         99.0,
		"identity_score":      10,
		"ci_first_pass":       false,
		"init_context_tokens": 500,
		"effective_tokens":    1000,
	})

	query := "view=cells&since=" + url.QueryEscape(ts.Add(-time.Minute).Format(time.RFC3339)) +
		"&until=" + url.QueryEscape(ts.Add(time.Minute).Format(time.RFC3339))
	var resp struct {
		Cells        []rollupContractCell `json:"cells"`
		ContextCells []rollupContextCell  `json:"context_cells"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, query, &resp)

	var cell *rollupContractCell
	for i := range resp.Cells {
		if resp.Cells[i].ComplexityTier == "C2" && resp.Cells[i].AgentRole == "engineer" && resp.Cells[i].QualityBucket == "mid" {
			cell = &resp.Cells[i]
		}
	}
	if cell == nil {
		t.Fatalf("missing C2/engineer/mid cell in %+v", resp.Cells)
	}
	if cell.TotalRuns != 2 {
		t.Errorf("total_runs = %d, want 2", cell.TotalRuns)
	}
	if cell.Lift.Sum != 10 || cell.Lift.N != 1 {
		t.Errorf("lift = %+v, want {10,1} (infra excluded)", cell.Lift)
	}
	if cell.WorktimeRatio.Sum != 0.5 || cell.WorktimeRatio.N != 1 {
		t.Errorf("worktime_ratio = %+v, want {0.5,1} (infra excluded)", cell.WorktimeRatio)
	}
	if cell.CostPerComplexity.Sum != 0.25 || cell.CostPerComplexity.N != 1 {
		t.Errorf("cost_per_complexity = %+v, want {0.25,1} (infra excluded)", cell.CostPerComplexity)
	}
	if cell.TurnsRatio.Sum != 2.0 || cell.TurnsRatio.N != 1 {
		t.Errorf("turns_ratio = %+v, want {2.0,1} (infra excluded)", cell.TurnsRatio)
	}
	if cell.IdentityScore.Sum != 90 || cell.IdentityScore.N != 1 {
		t.Errorf("identity_score = %+v, want {90,1} (infra excluded)", cell.IdentityScore)
	}
	if cell.FirstPassClean.Sum != 1 || cell.FirstPassClean.N != 1 {
		t.Errorf("first_pass_clean = %+v, want {1,1} (infra excluded)", cell.FirstPassClean)
	}
	var ctxCell *rollupContextCell
	for i := range resp.ContextCells {
		if resp.ContextCells[i].ModelID == "model-infra-test" {
			ctxCell = &resp.ContextCells[i]
		}
	}
	if ctxCell == nil || ctxCell.Lift.Sum != 10 || ctxCell.Lift.N != 1 {
		t.Errorf("context cell lift = %+v, want {10,1} (infra excluded)", ctxCell)
	}
}

func TestRsiRollup_ZeroDenominatorRatesAreNull(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	// Empty window (far in the past): totalRuns=0, agentRunsTotal=0, digest.N=0.
	emptySince := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	emptyUntil := emptySince.Add(time.Hour)
	emptyQuery := "since=" + url.QueryEscape(emptySince.Format(time.RFC3339)) +
		"&until=" + url.QueryEscape(emptyUntil.Format(time.RFC3339))

	code, summaryBody := rawRollupBody(t, testUserID, emptyQuery)
	if code != http.StatusOK {
		t.Fatalf("empty summary: %d %s", code, summaryBody)
	}
	if len(summaryBody) > 4096 {
		t.Fatalf("empty summary is %d bytes, budget is 4096", len(summaryBody))
	}
	var summaryRaw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(summaryBody), &summaryRaw); err != nil {
		t.Fatalf("decode empty summary: %v", err)
	}
	for _, field := range []string{"l0_infra_fail_rate", "l0_agent_fail_rate", "digest_bypass_rate"} {
		if got := strings.TrimSpace(string(summaryRaw[field])); got != "null" {
			t.Errorf("empty summary %s = %s, want null", field, got)
		}
	}

	code, cellsBody := rawRollupBody(t, testUserID, "view=cells&"+emptyQuery)
	if code != http.StatusOK {
		t.Fatalf("empty cells: %d %s", code, cellsBody)
	}
	var cellsRaw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(cellsBody), &cellsRaw); err != nil {
		t.Fatalf("decode empty cells: %v", err)
	}
	if got := strings.TrimSpace(string(cellsRaw["digest_bypass_rate"])); got != "null" {
		t.Errorf("empty cells digest_bypass_rate = %s, want null", got)
	}

	// Window with only an infra_failure run: totalRuns=1 (l0_infra_fail_rate=1),
	// agentRunsTotal=0 (l0_agent_fail_rate=null), digest.N=0 (digest_bypass_rate=null).
	ts := time.Date(2020, 2, 1, 12, 0, 0, 0, time.UTC)
	issueID := createIssueForMmxIntake(t, "mmx rollup infra-only zero denominators")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role":    "engineer",
		"created_at":    ts,
		"infra_failure": true,
	})
	infraQuery := "since=" + url.QueryEscape(ts.Add(-time.Minute).Format(time.RFC3339)) +
		"&until=" + url.QueryEscape(ts.Add(time.Minute).Format(time.RFC3339))

	code, infraSummaryBody := rawRollupBody(t, testUserID, infraQuery)
	if code != http.StatusOK {
		t.Fatalf("infra-only summary: %d %s", code, infraSummaryBody)
	}
	var infraSummary struct {
		L0InfraFailRate  *float64 `json:"l0_infra_fail_rate"`
		L0AgentFailRate  *float64 `json:"l0_agent_fail_rate"`
		DigestBypassRate *float64 `json:"digest_bypass_rate"`
	}
	if err := json.Unmarshal([]byte(infraSummaryBody), &infraSummary); err != nil {
		t.Fatalf("decode infra-only summary: %v", err)
	}
	if infraSummary.L0InfraFailRate == nil || *infraSummary.L0InfraFailRate != 1.0 {
		t.Errorf("infra-only l0_infra_fail_rate = %v, want 1.0", infraSummary.L0InfraFailRate)
	}
	if infraSummary.L0AgentFailRate != nil {
		t.Errorf("infra-only l0_agent_fail_rate = %v, want nil (JSON null)", *infraSummary.L0AgentFailRate)
	}
	if infraSummary.DigestBypassRate != nil {
		t.Errorf("infra-only digest_bypass_rate = %v, want nil (JSON null)", *infraSummary.DigestBypassRate)
	}
}
