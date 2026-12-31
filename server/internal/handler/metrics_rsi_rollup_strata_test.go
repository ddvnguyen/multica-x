package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

type rollupCell struct {
	ComplexityTier string `json:"complexity_tier"`
	AgentRole      string `json:"agent_role"`
	QualityBucket  string `json:"quality_bucket"`
	TotalRuns      int64  `json:"total_runs"`
	InfraFailures  int64  `json:"infra_failures"`
	AgentRuns      int64  `json:"agent_runs"`
	RawScore       struct {
		Sum int64 `json:"sum"`
		N   int64 `json:"n"`
	} `json:"raw_score"`
	ModelAdjScore struct {
		Sum int64 `json:"sum"`
		N   int64 `json:"n"`
	} `json:"model_adj_score"`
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

func TestRsiRollupCells_StratifiesByRoleAndQualityBucket(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	issueID := createIssueForMmxIntake(t, "mmx rollup strata")
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 80, "model_adj_score": 75})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 60})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "engineer", "raw_score": 40})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "reviewer", "raw_score": 56})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "reviewer", "infra_failure": true, "raw_score": 10})
	insertMmxRunScore(t, issueID, "C1", testutil.Cols{"agent_role": "reviewer", "outcome_class": "cancelled"})

	var resp struct {
		Cells []rollupCell `json:"cells"`
	}
	getMmxMetrics(t, testHandler.rsiRollup, testUserID, "view=cells", &resp)
	find := func(role, bucket string) rollupCell {
		t.Helper()
		for _, c := range resp.Cells {
			if c.ComplexityTier == "C1" && c.AgentRole == role && c.QualityBucket == bucket {
				return c
			}
		}
		t.Fatalf("no cell for C1/%s/%s in %+v", role, bucket, resp.Cells)
		return rollupCell{}
	}

	if c := find("engineer", "high"); c.RawScore.Sum != 80 || c.RawScore.N != 1 || c.ModelAdjScore.Sum != 75 || c.ModelAdjScore.N != 1 {
		t.Fatalf("engineer/high = %+v, want raw {80,1} adj {75,1}", c)
	}
	if c := find("engineer", "mid"); c.RawScore.Sum != 60 || c.RawScore.N != 1 {
		t.Fatalf("engineer/mid = %+v, want raw {60,1}", c)
	}
	if c := find("engineer", "low"); c.RawScore.Sum != 40 || c.RawScore.N != 1 {
		t.Fatalf("engineer/low = %+v, want raw {40,1}", c)
	}
	// 56 is the top of the low band.
	if c := find("reviewer", "low"); c.RawScore.Sum != 56 || c.RawScore.N != 1 {
		t.Fatalf("reviewer/low = %+v, want raw {56,1} (56 is in low)", c)
	}
	// Infra runs get their own bucket and add nothing to the quality sums.
	if c := find("reviewer", "infra"); c.InfraFailures != 1 || c.AgentRuns != 0 || c.RawScore.N != 0 || c.RawScore.Sum != 0 {
		t.Fatalf("reviewer/infra = %+v, want one infra run with no score contribution", c)
	}
	// A cancelled run has no score and is counted as an agent run (M-1278 contract).
	if c := find("reviewer", "unscored"); c.AgentRuns != 1 || c.RawScore.N != 0 {
		t.Fatalf("reviewer/unscored = %+v, want one agent run with no score", c)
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
			insertMmxRunScore(t, issueID, "C2", testutil.Cols{"agent_role": role, "raw_score": 60})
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
