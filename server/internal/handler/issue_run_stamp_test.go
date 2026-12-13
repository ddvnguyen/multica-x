package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestListIssuesSerializesLatestRunStamp pins the M-907 wire contract: a
// Role-triggered run stamps its tier on the issue list row (explicit for a
// pinned pick, auto for the resolver, with the S3 failover lineage when the
// run is a replacement), while a plain-Agent run and an issue with no visible
// run serialise no latest_run key at all.
func TestListIssuesSerializesLatestRunStamp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentID := createHandlerTestAgent(t, "IssueRunStamp", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "stamp-tier",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	pinnedIssue := dbfx.Issue(t, "stamp pinned issue")
	autoIssue := dbfx.Issue(t, "stamp auto issue")
	plainIssue := dbfx.Issue(t, "stamp plain issue")
	emptyIssue := dbfx.Issue(t, "stamp empty issue")

	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":        pinnedIssue,
		"runtime_id":      runtimeID,
		"status":          "completed",
		"tier_id":         tierID,
		"tier_explicit":   true,
		"model_override":  "stamp-tier",
	})
	oldTierID := "99999999-9999-9999-9999-999999999999"
	autoTask := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":       autoIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierID,
		"tier_explicit":  false,
		"model_override": "stamp-tier",
		"context": testutil.Raw(fmt.Sprintf(`'{"failover_from": {"tier_id": "%s", "tier_name": "old-tier", "runtime_id": "%s", "reason": "provider_quota_limit"}}'::jsonb`, oldTierID, runtimeID)),
	})
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1`, autoTask); err != nil {
		t.Fatalf("backdate auto run: %v", err)
	}
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":   plainIssue,
		"runtime_id": runtimeID,
		"status":     "completed",
	})

	list := func() map[string]IssueResponse {
		t.Helper()
		path := fmt.Sprintf("/api/issues?workspace_id=%s&ids=%s,%s,%s,%s&limit=100",
			testWorkspaceID, pinnedIssue, autoIssue, plainIssue, emptyIssue)
		var resp struct {
			Issues []IssueResponse `json:"issues"`
			Total  int64           `json:"total"`
		}
		testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, path, nil)).
			Want(http.StatusOK).JSON(&resp)
		byID := make(map[string]IssueResponse, len(resp.Issues))
		for _, issue := range resp.Issues {
			byID[issue.ID] = issue
		}
		return byID
	}

	byID := list()
	if len(byID) != 4 {
		t.Fatalf("list returned %d of 4 stamp issues", len(byID))
	}

	pinned := byID[pinnedIssue]
	if pinned.LatestRun == nil {
		t.Fatal("pinned issue has no latest_run stamp")
	}
	if pinned.LatestRun.TierID != tierID {
		t.Errorf("pinned tier_id = %q, want %q", pinned.LatestRun.TierID, tierID)
	}
	if !pinned.LatestRun.TierExplicit {
		t.Error("pinned run tier_explicit = false, want true")
	}
	if pinned.LatestRun.TierName != "stamp-tier" {
		t.Errorf("pinned tier_name = %q, want stamp-tier (read-time hydration)", pinned.LatestRun.TierName)
	}
	if pinned.LatestRun.ModelOverride != "stamp-tier" {
		t.Errorf("pinned model_override = %q, want stamp-tier", pinned.LatestRun.ModelOverride)
	}
	if pinned.LatestRun.FailoverFrom != nil {
		t.Errorf("pinned run failover_from = %+v, want nil", pinned.LatestRun.FailoverFrom)
	}

	auto := byID[autoIssue]
	if auto.LatestRun == nil {
		t.Fatal("auto issue has no latest_run stamp")
	}
	if auto.LatestRun.TierID != tierID {
		t.Errorf("auto tier_id = %q, want %q", auto.LatestRun.TierID, tierID)
	}
	if auto.LatestRun.TierExplicit {
		t.Error("auto run tier_explicit = true, want false")
	}
	if auto.LatestRun.FailoverFrom == nil {
		t.Fatal("auto replacement run has no failover_from lineage")
	} else {
		if auto.LatestRun.FailoverFrom.TierName != "old-tier" {
			t.Errorf("failover tier_name = %q, want old-tier", auto.LatestRun.FailoverFrom.TierName)
		}
		if auto.LatestRun.FailoverFrom.Reason != "provider_quota_limit" {
			t.Errorf("failover reason = %q, want provider_quota_limit", auto.LatestRun.FailoverFrom.Reason)
		}
	}

	plain := byID[plainIssue]
	if plain.LatestRun != nil {
		t.Errorf("plain-Agent run stamped latest_run = %+v, want absent", plain.LatestRun)
	}
	empty := byID[emptyIssue]
	if empty.LatestRun != nil {
		t.Errorf("runless issue stamped latest_run = %+v, want absent", empty.LatestRun)
	}

	// The stamp follows the LATEST visible run: a newer explicit run on the
	// auto issue displaces the failover lineage entirely.
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":       autoIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierID,
		"tier_explicit":  true,
		"model_override": "stamp-tier",
	})
	displaced := list()[autoIssue]
	if displaced.LatestRun == nil {
		t.Fatal("auto issue lost its stamp after a newer run")
	}
	if !displaced.LatestRun.TierExplicit {
		t.Error("newest run is explicit, stamp still shows auto")
	}
	if displaced.LatestRun.FailoverFrom != nil {
		t.Errorf("newest run is not a replacement, stamp still carries failover_from = %+v",
			displaced.LatestRun.FailoverFrom)
	}

	// A deleted tier drops only the read-time name; the id and stamped model
	// stay so the client can fall back without losing which run this was.
	if _, err := testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID); err != nil {
		t.Fatalf("delete tier: %v", err)
	}
	deleted := list()[pinnedIssue]
	if deleted.LatestRun == nil {
		t.Fatal("pinned issue lost its stamp after the tier was deleted")
	}
	if deleted.LatestRun.TierName != "" {
		t.Errorf("tier_name after delete = %q, want empty", deleted.LatestRun.TierName)
	}
	if deleted.LatestRun.TierID != tierID {
		t.Errorf("tier_id after delete = %q, want %q", deleted.LatestRun.TierID, tierID)
	}
}

// TestListIssuesLatestRunFollowsNewestRun pins the DISTINCT ON ordering: when
// two visible runs share an issue, the stamp comes from the newer created_at,
// not from row or id order.
func TestListIssuesLatestRunFollowsNewestRun(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentID := createHandlerTestAgent(t, "IssueRunStampOrder", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)
	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "stamp-order-tier",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	issueID := dbfx.Issue(t, "stamp ordering issue")
	firstTask := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":      issueID,
		"runtime_id":    runtimeID,
		"status":        "completed",
		"tier_id":       tierID,
		"tier_explicit": false,
	})
	secondTask := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":      issueID,
		"runtime_id":    runtimeID,
		"status":        "completed",
		"tier_explicit": false,
	})
	// Same-instant inserts would leave the pick to the id tiebreak, so pin
	// the order explicitly: the untiered run is the newer one.
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1`, firstTask); err != nil {
		t.Fatalf("backdate first run: %v", err)
	}

	path := fmt.Sprintf("/api/issues?workspace_id=%s&ids=%s&limit=100", testWorkspaceID, issueID)
	var resp struct {
		Issues []IssueResponse `json:"issues"`
	}
	testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, path, nil)).
		Want(http.StatusOK).JSON(&resp)
	if len(resp.Issues) != 1 {
		t.Fatalf("list returned %d rows, want 1", len(resp.Issues))
	}
	if resp.Issues[0].LatestRun != nil {
		t.Errorf("newest run is untiered, stamp = %+v, want absent", resp.Issues[0].LatestRun)
	}

	// Flip it: backdate the untiered run instead and the tiered run stamps.
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1`, secondTask); err != nil {
		t.Fatalf("backdate second run: %v", err)
	}
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() WHERE id = $1`, firstTask); err != nil {
		t.Fatalf("restore first run: %v", err)
	}
	testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, path, nil)).
		Want(http.StatusOK).JSON(&resp)
	if len(resp.Issues) != 1 {
		t.Fatalf("list returned %d rows, want 1", len(resp.Issues))
	}
	stamp := resp.Issues[0].LatestRun
	if stamp == nil {
		t.Fatal("newest run is tiered, stamp absent")
	}
	if stamp.TierID != tierID {
		t.Errorf("stamp tier_id = %q, want %q", stamp.TierID, tierID)
	}
}

// TestDecodeTaskFailoverFrom pins the context -> lineage degradation: a valid
// S3 stamp decodes, anything else degrades to nil so the badge renders
// without the "switched from" line instead of failing the row.
func TestDecodeTaskFailoverFrom(t *testing.T) {
	full := decodeTaskFailoverFrom([]byte(`{"failover_from": {"tier_id": "t", "tier_name": "old", "runtime_id": "r", "reason": "provider_quota_limit"}}`))
	if full == nil {
		t.Fatal("valid failover_from decoded to nil")
	}
	if full.TierID != "t" || full.TierName != "old" || full.RuntimeID != "r" || full.Reason != "provider_quota_limit" {
		t.Errorf("decoded = %+v, want all four fields", full)
	}

	for name, raw := range map[string]string{
		"empty context":   ``,
		"null context":    `null`,
		"no lineage key":  `{"wakeup_id": "w"}`,
		"null lineage":    `{"failover_from": null}`,
		"empty lineage":   `{"failover_from": {}}`,
		"malformed json":  `{"failover_from": `,
		"wrong shape":     `{"failover_from": "quota"}`,
	} {
		if got := decodeTaskFailoverFrom([]byte(raw)); got != nil {
			t.Errorf("%s decoded to %+v, want nil", name, got)
		}
	}
}

// TestLatestRunStampFromRow pins the row -> stamp mapping, including the
// plain-run exclusion that keeps TierBadge off legacy single-runtime rows.
func TestLatestRunStampFromRow(t *testing.T) {
	tierUUID := parseUUID("11111111-1111-1111-1111-111111111111")
	rtUUID := parseUUID("22222222-2222-2222-2222-222222222222")

	plain := latestRunStampFromRow(db.ListLatestRunStampsForIssuesRow{})
	if plain != nil {
		t.Errorf("empty row mapped to %+v, want nil", plain)
	}

	stamp := latestRunStampFromRow(db.ListLatestRunStampsForIssuesRow{
		IssueID:       parseUUID("33333333-3333-3333-3333-333333333333"),
		TierID:        tierUUID,
		TierExplicit:  true,
		TierParked:    true,
		ModelOverride: pgtype.Text{String: "m", Valid: true},
		RuntimeID:     rtUUID,
		Context:       []byte(`{"failover_from": {"reason": "runtime_offline"}}`),
	})
	if stamp == nil {
		t.Fatal("tiered row mapped to nil")
	}
	if stamp.TierID != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("TierID = %q", stamp.TierID)
	}
	if !stamp.TierExplicit || !stamp.TierParked {
		t.Errorf("flags lost: explicit=%v parked=%v", stamp.TierExplicit, stamp.TierParked)
	}
	if stamp.ModelOverride != "m" {
		t.Errorf("ModelOverride = %q", stamp.ModelOverride)
	}
	if stamp.RuntimeID != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("RuntimeID = %q", stamp.RuntimeID)
	}
	if stamp.FailoverFrom == nil || stamp.FailoverFrom.Reason != "runtime_offline" {
		t.Errorf("FailoverFrom = %+v", stamp.FailoverFrom)
	}
	// TierName is never stored on the row: the hydration step fills it.
	if stamp.TierName != "" {
		t.Errorf("TierName = %q, want empty before hydration", stamp.TierName)
	}

	// A model-only row (tier deleted after the run) still stamps so the
	// client can name the run; a parked-but-untiered row cannot exist, but if
	// it did the model gate keeps the badge off.
	modelOnly := latestRunStampFromRow(db.ListLatestRunStampsForIssuesRow{
		ModelOverride: pgtype.Text{String: "m", Valid: true},
	})
	if modelOnly == nil || modelOnly.ModelOverride != "m" {
		t.Errorf("model-only row mapped to %+v", modelOnly)
	}
}

// TestUnstampedIssueOmitsLatestRunKeyFromJSON pins the omitempty half of the
// contract: an issue with no visible run must not serialise latest_run, so
// existing clients see the payload they always did.
func TestUnstampedIssueOmitsLatestRunKeyFromJSON(t *testing.T) {
	raw, err := json.Marshal(IssueResponse{ID: "x"})
	if err != nil {
		t.Fatalf("marshal IssueResponse: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, present := decoded["latest_run"]; present {
		t.Errorf("unstamped issue serialises latest_run: %s", raw)
	}

	inboxRaw, err := json.Marshal(InboxItemResponse{ID: "x"})
	if err != nil {
		t.Fatalf("marshal InboxItemResponse: %v", err)
	}
	var inboxDecoded map[string]any
	if err := json.Unmarshal(inboxRaw, &inboxDecoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, present := inboxDecoded["latest_run"]; present {
		t.Errorf("unstamped inbox row serialises latest_run: %s", inboxRaw)
	}
}

// TestHydrateIssueRunStampsSkipsEmptyPage guards the no-query half of the
// hydration contract: an empty page must return without touching the database
// (nil Queries panics on use), which keeps list endpoints free of needless
// round trips.
func TestHydrateIssueRunStampsSkipsEmptyPage(t *testing.T) {
	h := &Handler{}
	h.hydrateIssueRunStamps(context.Background(), pgtype.UUID{}, nil)
	h.hydrateInboxRunStamps(context.Background(), pgtype.UUID{}, nil)
}

// TestListIssueTableRowsSerializesLatestRunStamp pins that the table rows
// endpoint — the one the web list and board actually consume — hydrates the
// same M-907 stamp as GET /api/issues. Regression from PR #549: it stamped the
// list endpoint only, so the deployed list/board rendered no badge.
func TestListIssueTableRowsSerializesLatestRunStamp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentID := createHandlerTestAgent(t, "IssueTableRunStamp", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)
	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "table-stamp-tier",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})
	project := dbfx.Insert(t, "project", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"title":        "table stamp project",
	})

	pinnedIssue := dbfx.Issue(t, "table stamp pinned", testutil.Cols{"project_id": project})
	autoIssue := dbfx.Issue(t, "table stamp auto", testutil.Cols{"project_id": project})
	plainIssue := dbfx.Issue(t, "table stamp plain", testutil.Cols{"project_id": project})
	emptyIssue := dbfx.Issue(t, "table stamp empty", testutil.Cols{"project_id": project})

	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":       pinnedIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierID,
		"tier_explicit":  true,
		"model_override": "table-stamp-tier",
	})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":       autoIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierID,
		"tier_explicit":  false,
		"model_override": "table-stamp-tier",
	})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":   plainIssue,
		"runtime_id": runtimeID,
		"status":     "completed",
	})

	var rows issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows, newRequest(http.MethodPost, "/api/issues/table/rows", issueTableRowsRequest{
		Query: issueTableQuerySpec{
			Scope:   issueTableScope{Kind: "workspace"},
			Filters: issueTableFiltersRequest{ProjectIDs: []string{project}},
			Sort:    issueTableSortRequest{Field: "title", Direction: "asc"},
		},
		Group: issueTableGroupSpec{Kind: "none"},
		Page:  issueTablePageRequest{Limit: 100},
	})).Want(http.StatusOK).JSON(&rows)

	byID := make(map[string]IssueResponse, len(rows.Rows))
	for _, row := range rows.Rows {
		byID[row.Issue.ID] = row.Issue
	}
	if len(byID) != 4 {
		t.Fatalf("table rows returned %d of 4 stamp issues", len(byID))
	}

	pinned := byID[pinnedIssue]
	if pinned.LatestRun == nil {
		t.Fatal("pinned table row has no latest_run stamp")
	}
	if pinned.LatestRun.TierID != tierID {
		t.Errorf("pinned table tier_id = %q, want %q", pinned.LatestRun.TierID, tierID)
	}
	if !pinned.LatestRun.TierExplicit {
		t.Error("pinned table run tier_explicit = false, want true")
	}
	if pinned.LatestRun.TierName != "table-stamp-tier" {
		t.Errorf("pinned table tier_name = %q, want table-stamp-tier", pinned.LatestRun.TierName)
	}

	auto := byID[autoIssue]
	if auto.LatestRun == nil {
		t.Fatal("auto table row has no latest_run stamp")
	}
	if auto.LatestRun.TierExplicit {
		t.Error("auto table run tier_explicit = true, want false")
	}

	if byID[plainIssue].LatestRun != nil {
		t.Errorf("plain-Agent table row stamped latest_run = %+v, want absent", byID[plainIssue].LatestRun)
	}
	if byID[emptyIssue].LatestRun != nil {
		t.Errorf("runless table row stamped latest_run = %+v, want absent", byID[emptyIssue].LatestRun)
	}
}
