package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type rollupCell struct {
	ComplexityTier string `json:"complexity_tier"`
	AgentRole      string `json:"agent_role"`
	QualityBucket  string `json:"quality_bucket"`
	TotalRuns      int64  `json:"total_runs"`
	InfraFailures  int64  `json:"infra_failures"`
	AgentRuns      int64  `json:"agent_runs"`
	RawScore       struct {
		Sum float64 `json:"sum"`
		N   int64   `json:"n"`
	} `json:"raw_score"`
	ModelAdjScore struct {
		Sum float64 `json:"sum"`
		N   int64   `json:"n"`
	} `json:"model_adj_score"`
	AdjustedScore struct {
		Sum float64 `json:"sum"`
		N   int64   `json:"n"`
	} `json:"adjusted_score"`
}

// rawRollupBody calls the rollup handler directly so the test can see the
// encoded size, which the summary budget is defined on.
func rawRollupBody(t *testing.T, userID, query string) (int, string) {
	t.Helper()
	req := newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/metrics/rsi-rollup?"+query, nil)
	req = withURLParam(asUser(req, userID), "id", testWorkspaceID)
	w := httptest.NewRecorder()
	testHandler.rsiRollup(w, req)
	return w.Code, w.Body.String()
}

func findRollupCell(t *testing.T, cells []rollupCell, tier, role, bucket string) rollupCell {
	t.Helper()
	for _, c := range cells {
		if c.ComplexityTier == tier && c.AgentRole == role && c.QualityBucket == bucket {
			return c
		}
	}
	t.Fatalf("no cell for %s/%s/%s in %+v", tier, role, bucket, cells)
	return rollupCell{}
}

func TestRsiRollupCells_StratifiesByModelQualityBand(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup strata")
	// Same raw_score, different model quality bands: must land in different buckets.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 60, "model_quality": "60"})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 60, "model_quality": "75", "model_adj_score": 55})
	// 56 is the top of the low band; 69 is the bottom of high.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 40, "model_quality": "56"})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 70, "model_quality": "69"})
	// No rating: unrated, even with a score.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 80})
	// Infra failure in the high band: counted, but never summed.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 10, "model_quality": "75", "infra_failure": true})
	// Cancelled: agent run with no score, unrated.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "outcome_class": "cancelled"})

	var resp struct {
		Cells []rollupCell `json:"cells"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)

	if c := findRollupCell(t, resp.Cells, "C1", "engineer", "mid"); c.RawScore.Sum != 60 || c.RawScore.N != 1 {
		t.Fatalf("mid = %+v, want raw {60,1}", c)
	}
	if c := findRollupCell(t, resp.Cells, "C1", "engineer", "high"); c.RawScore.Sum != 130 || c.RawScore.N != 2 || c.ModelAdjScore.Sum != 55 || c.ModelAdjScore.N != 1 {
		t.Fatalf("high = %+v, want raw {130,2} (60 at q75, 70 at q69) adj {55,1}", c)
	}
	if c := findRollupCell(t, resp.Cells, "C1", "engineer", "low"); c.RawScore.Sum != 40 || c.RawScore.N != 1 {
		t.Fatalf("low = %+v, want raw {40,1}", c)
	}
	if c := findRollupCell(t, resp.Cells, "C1", "engineer", "unrated"); c.TotalRuns != 2 || c.RawScore.Sum != 80 || c.RawScore.N != 1 || c.AgentRuns != 2 {
		t.Fatalf("unrated = %+v, want 2 runs (scored 80 and cancelled) and raw {80,1}", c)
	}
	// Infra stays in its quality cell as a count and contributes nothing to sums.
	if c := findRollupCell(t, resp.Cells, "C1", "engineer", "high"); c.InfraFailures != 1 || c.AgentRuns != 2 {
		t.Fatalf("high infra = %+v, want 1 infra failure and 2 agent runs", c)
	}
}

func TestRsiRollupCells_AdjustedScoreKeepsRetroWhenNewerRunUnscored(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	issueID := createIssueForMmxIntake(t, "mmx rollup retro anchor")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{
		"agent_role": "engineer", "raw_score": 60, "model_quality": "60",
		"created_at": testutil.Raw("now() - interval '1 hour'"),
	})
	// Newer cancelled run with no score must not swallow the retro adjustment.
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "outcome_class": "cancelled"})

	if _, err := testHandler.Queries.InsertMmxRetroEvent(ctx, db.InsertMmxRetroEventParams{
		WorkspaceID: parseUUID(testWorkspaceID),
		IssueID:     parseUUID(issueID),
		Kind:        "owner_done",
		Delta:       5,
		SourceKey:   "test-retro-anchor-" + issueID,
	}); err != nil {
		t.Fatalf("insert retro event: %v", err)
	}
	if err := testHandler.Queries.RecomputeMmxRetroAdjustment(ctx, parseUUID(issueID)); err != nil {
		t.Fatalf("recompute retro: %v", err)
	}

	var resp struct {
		Cells []rollupCell `json:"cells"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)
	scored := findRollupCell(t, resp.Cells, "C1", "engineer", "mid")
	if scored.RawScore.Sum != 60 || scored.AdjustedScore.Sum != 65 || scored.AdjustedScore.N != 1 {
		t.Fatalf("scored run = %+v, want raw 60 and adjusted {65,1}", scored)
	}
}

func TestRsiRollupCells_ActiveWipCountsRoleSubtypeUnderTierRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	wip := func() map[string]int64 {
		t.Helper()
		var resp struct {
			ActiveWipByRole map[string]int64 `json:"active_wip_by_role"`
		}
		getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)
		return resp.ActiveWipByRole
	}
	before := wip()

	// A Role-subtype agent has role NULL and carries its role in tier_role.
	agentID := dbfx.Agent(t, "wip role subtype agent", testRuntimeID, testutil.Cols{
		"subtype":   "role",
		"tier_role": "engineer",
	})
	dbfx.Task(t, agentID, testutil.Cols{"status": "running", "runtime_id": testRuntimeID})

	after := wip()
	if got, want := after["engineer"], before["engineer"]+1; got != want {
		t.Errorf("active_wip_by_role[engineer] = %d, want %d (Role-subtype agent must count under tier_role)", got, want)
	}
	if got, want := after["unknown"], before["unknown"]; got != want {
		t.Errorf("active_wip_by_role[unknown] = %d, want %d (Role-subtype agent must not collapse to unknown)", got, want)
	}
}

func TestRsiRollupSummary_CapsRolesAndStaysUnder4KB(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup summary budget")
	for i := range 12 {
		role := fmt.Sprintf("role-with-a-deliberately-long-name-%02d", i)
		for range i + 1 {
			insertMmxRunScore(t, issueID, "C2", testutil.Cols{"agent_role": role, "raw_score": 60, "model_quality": "60"})
		}
	}

	code, body := rawRollupBody(t, testUserID, "")
	if code != http.StatusOK {
		t.Fatalf("summary: %d %s", code, body)
	}
	if n := len(body); n > 4096 {
		t.Fatalf("summary is %d bytes, budget is 4096", n)
	}
	var resp struct {
		ByRole []struct {
			AgentRole string `json:"agent_role"`
		} `json:"by_role"`
		RolesOmitted int `json:"roles_omitted"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "", &resp)
	if len(resp.ByRole) != mmxRollupRoleCap || resp.RolesOmitted != 2 {
		t.Fatalf("by_role=%d roles_omitted=%d, want %d and 2", len(resp.ByRole), resp.RolesOmitted, mmxRollupRoleCap)
	}
	// Busiest roles first: role-11 has the most runs.
	if resp.ByRole[0].AgentRole != "role-with-a-deliberately-long-name-11" {
		t.Fatalf("first role = %q, want the busiest one", resp.ByRole[0].AgentRole)
	}
	names := []string{}
	for _, r := range resp.ByRole {
		names = append(names, r.AgentRole)
	}
	if slices.Contains(names, "role-with-a-deliberately-long-name-00") {
		t.Fatalf("least-busy role leaked past the cap: %v", names)
	}
}

func TestRsiRollup_RejectsUnknownView(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	code, body := rawRollupBody(t, testUserID, "view=bogus")
	if code != http.StatusBadRequest || !strings.Contains(body, "view must be summary or cells") {
		t.Fatalf("view=bogus: %d %s, want 400", code, body)
	}
}
