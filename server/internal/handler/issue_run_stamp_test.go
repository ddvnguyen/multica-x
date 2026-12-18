package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

// TestListIssueTableRowsHydratesLatestRunStamp pins the M-907 follow-up: the
// web list and board render from POST /api/issues/table/rows, not from GET
// /api/issues, so ListIssueTableRows must hydrate the same latest-run stamp.
// A tier-stamped issue carries latest_run on its table row; a plain-Agent run
// leaves the key absent.
func TestListIssueTableRowsHydratesLatestRunStamp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentID := createHandlerTestAgent(t, "TableRowRunStamp", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "table-row-stamp-tier",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	stampedIssue := dbfx.Issue(t, "table row stamped issue")
	plainIssue := dbfx.Issue(t, "table row plain issue")
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":       stampedIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierID,
		"tier_explicit":  true,
		"model_override": "table-row-stamp-tier",
	})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":   plainIssue,
		"runtime_id": runtimeID,
		"status":     "completed",
	})

	var response issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows,
		newRequest(http.MethodPost, "/api/issues/table/rows", map[string]any{
			"query": map[string]any{
				"scope": map[string]any{"kind": "workspace"},
				"filters": map[string]any{
					"working_issue_ids": []string{stampedIssue, plainIssue},
				},
				"sort": map[string]any{
					"field":     "position",
					"direction": "asc",
				},
			},
			"group":     map[string]any{"kind": "none"},
			"hierarchy": map[string]any{"enabled": false},
			"page":      map[string]any{"limit": 10},
		})).Want(http.StatusOK).JSON(&response)

	byID := make(map[string]IssueResponse, len(response.Rows))
	for _, row := range response.Rows {
		byID[row.Issue.ID] = row.Issue
	}
	if len(byID) != 2 {
		t.Fatalf("table rows returned %d of 2 stamp issues", len(byID))
	}
	stamped, ok := byID[stampedIssue]
	if !ok {
		t.Fatal("stamped issue missing from table rows")
	}
	if stamped.LatestRun == nil {
		t.Fatal("stamped issue table row has no latest_run stamp")
	}
	if stamped.LatestRun.TierID != tierID {
		t.Errorf("table row tier_id = %q, want %q", stamped.LatestRun.TierID, tierID)
	}
	if stamped.LatestRun.TierName != "table-row-stamp-tier" {
		t.Errorf("table row tier_name = %q, want table-row-stamp-tier (read-time hydration)",
			stamped.LatestRun.TierName)
	}
	plain, ok := byID[plainIssue]
	if !ok {
		t.Fatal("plain issue missing from table rows")
	}
	if plain.LatestRun != nil {
		t.Errorf("plain-Agent table row stamped latest_run = %+v, want absent", plain.LatestRun)
	}
}

// insertStampTier creates an enabled model tier for the stamp tests.
func insertStampTier(t *testing.T, name string) string {
	t.Helper()
	id := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         name,
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, id)
	})
	return id
}

// bindStampTier inserts the sticky issue_role_tier_binding row for an issue.
func bindStampTier(t *testing.T, issueID, agentID, tierID, boundBy string) {
	t.Helper()
	dbfx.InsertNoID(t, "issue_role_tier_binding", testutil.Cols{
		"issue_id": issueID,
		"agent_id": agentID,
		"tier_id":  tierID,
		"bound_by": boundBy,
	}, "issue_id = $1 AND agent_id = $2", issueID, agentID)
}

// listStampIssues reads the latest_run stamps from GET /api/issues for the
// given issue ids.
func listStampIssues(t *testing.T, ids ...string) map[string]IssueResponse {
	t.Helper()
	path := fmt.Sprintf("/api/issues?workspace_id=%s&ids=%s&limit=100",
		testWorkspaceID, strings.Join(ids, ","))
	var resp struct {
		Issues []IssueResponse `json:"issues"`
	}
	testutil.Call(t, testHandler.ListIssues, newRequest(http.MethodGet, path, nil)).
		Want(http.StatusOK).JSON(&resp)
	byID := make(map[string]IssueResponse, len(resp.Issues))
	for _, issue := range resp.Issues {
		byID[issue.ID] = issue
	}
	return byID
}

// assertStamp pins the stamp fields a test expects.
func assertStamp(t *testing.T, label string, stamp *IssueRunStamp, tierID, tierName string, explicit, parked bool, model string) {
	t.Helper()
	if stamp == nil {
		t.Fatalf("%s: no latest_run stamp", label)
	}
	if stamp.TierID != tierID {
		t.Errorf("%s: tier_id = %q, want %q", label, stamp.TierID, tierID)
	}
	if stamp.TierName != tierName {
		t.Errorf("%s: tier_name = %q, want %q", label, stamp.TierName, tierName)
	}
	if stamp.TierExplicit != explicit {
		t.Errorf("%s: tier_explicit = %v, want %v", label, stamp.TierExplicit, explicit)
	}
	if stamp.TierParked != parked {
		t.Errorf("%s: tier_parked = %v, want %v", label, stamp.TierParked, parked)
	}
	if stamp.ModelOverride != model {
		t.Errorf("%s: model_override = %q, want %q", label, stamp.ModelOverride, model)
	}
}

// TestLatestRunStampBindingPrecedenceAndNoCrossAgentLeak pins the M-999
// binding contract: the stamp tier comes from the sticky (issue, assignee Role)
// binding, and another agent's newer run never contributes tier, model,
// runtime, parked or failover metadata.
func TestLatestRunStampBindingPrecedenceAndNoCrossAgentLeak(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentA := createHandlerTestAgent(t, "StampRoleA", []byte("[]"))
	agentB := createHandlerTestAgent(t, "StampOtherB", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)
	tierBound := insertStampTier(t, "bound-tier")
	tierOther := insertStampTier(t, "other-tier")
	oldTierID := "99999999-9999-9999-9999-999999999999"

	// Bound Role has its own run on the bound tier, but the other agent's run
	// is newer and carries failover / parked / model metadata that must not leak.
	boundIssue := dbfx.Issue(t, "stamp bound issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentA,
	})
	bindStampTier(t, boundIssue, agentA, tierBound, "auto")
	roleRun := dbfx.Task(t, agentA, testutil.Cols{
		"issue_id":       boundIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierBound,
		"tier_explicit":  false,
		"model_override": "bound-model",
	})
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1`, roleRun); err != nil {
		t.Fatalf("backdate role run: %v", err)
	}
	dbfx.Task(t, agentB, testutil.Cols{
		"issue_id":       boundIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierOther,
		"tier_explicit":  true,
		"tier_parked":    true,
		"model_override": "other-model",
		"context": testutil.Raw(fmt.Sprintf(
			`'{"failover_from": {"tier_id": "%s", "tier_name": "old-tier", "reason": "provider_quota_limit"}}'::jsonb`,
			oldTierID)),
	})

	// Bound Role has no run yet: the other agent's run must not populate any
	// metadata; only the binding's tier and explicit flag show.
	noRunIssue := dbfx.Issue(t, "stamp bound no run", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentA,
	})
	bindStampTier(t, noRunIssue, agentA, tierBound, "explicit")
	dbfx.Task(t, agentB, testutil.Cols{
		"issue_id":       noRunIssue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierOther,
		"tier_explicit":  false,
		"tier_parked":    true,
		"model_override": "leak-model",
		"context": testutil.Raw(fmt.Sprintf(
			`'{"failover_from": {"tier_id": "%s", "tier_name": "leak-tier", "reason": "provider_quota_limit"}}'::jsonb`,
			oldTierID)),
	})

	byID := listStampIssues(t, boundIssue, noRunIssue)

	bound := byID[boundIssue].LatestRun
	assertStamp(t, "bound with role run", bound, tierBound, "bound-tier", false, false, "bound-model")
	if bound != nil && bound.FailoverFrom != nil {
		t.Errorf("bound with role run: failover_from = %+v, want nil (other agent's lineage leaked)", bound.FailoverFrom)
	}

	noRun := byID[noRunIssue].LatestRun
	assertStamp(t, "bound without role run", noRun, tierBound, "bound-tier", true, false, "")
	if noRun != nil {
		if noRun.RuntimeID != "" {
			t.Errorf("bound without role run: runtime_id = %q, want empty (other agent leaked)", noRun.RuntimeID)
		}
		if noRun.FailoverFrom != nil {
			t.Errorf("bound without role run: failover_from = %+v, want nil (other agent leaked)", noRun.FailoverFrom)
		}
	}
}

// TestLatestRunStampRoleOnlyFallback pins the M-999 fallback without a
// binding: the stamp follows only the assigned Role's own latest run, never
// another agent's newer run (and is absent when the Role has not run).
func TestLatestRunStampRoleOnlyFallback(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentA := createHandlerTestAgent(t, "StampFallbackA", []byte("[]"))
	agentB := createHandlerTestAgent(t, "StampFallbackB", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)
	tierA := insertStampTier(t, "role-tier-a")
	tierB := insertStampTier(t, "role-tier-b")

	issue := dbfx.Issue(t, "stamp role fallback issue", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentA,
	})
	roleRun := dbfx.Task(t, agentA, testutil.Cols{
		"issue_id":       issue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierA,
		"tier_explicit":  false,
		"model_override": "role-model",
	})
	if _, err := testPool.Exec(context.Background(),
		`UPDATE agent_task_queue SET created_at = now() - interval '1 hour' WHERE id = $1`, roleRun); err != nil {
		t.Fatalf("backdate role run: %v", err)
	}
	dbfx.Task(t, agentB, testutil.Cols{
		"issue_id":       issue,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierB,
		"tier_explicit":  true,
		"model_override": "other-model",
	})

	neverRun := dbfx.Issue(t, "stamp role never ran", testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentA,
	})
	dbfx.Task(t, agentB, testutil.Cols{
		"issue_id":       neverRun,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierB,
		"model_override": "other-model",
	})

	byID := listStampIssues(t, issue, neverRun)
	assertStamp(t, "role fallback", byID[issue].LatestRun, tierA, "role-tier-a", false, false, "role-model")
	if neverRunStamp := byID[neverRun].LatestRun; neverRunStamp != nil {
		t.Errorf("assigned Role with no run stamped latest_run = %+v, want absent (other agent's run leaked)", neverRunStamp)
	}
}

// TestLatestRunStampParityAcrossSurfaces pins the M-999 consistency contract:
// GetIssue, ListChildIssues, ListChildrenByParents and UpdateIssue emit the
// same bound-identity latest_run stamp as ListIssues.
func TestLatestRunStampParityAcrossSurfaces(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}

	agentA := createHandlerTestAgent(t, "StampParityA", []byte("[]"))
	runtimeID := handlerTestRuntimeID(t)
	tierBound := insertStampTier(t, "parity-tier")

	parent := dbfx.Issue(t, "stamp parity parent")
	child := dbfx.Issue(t, "stamp parity child", testutil.Cols{
		"parent_issue_id": parent,
		"assignee_type": "agent",
		"assignee_id":   agentA,
	})
	bindStampTier(t, child, agentA, tierBound, "auto")
	dbfx.Task(t, agentA, testutil.Cols{
		"issue_id":       child,
		"runtime_id":     runtimeID,
		"status":         "completed",
		"tier_id":        tierBound,
		"tier_explicit":  false,
		"model_override": "parity-model",
	})

	// ListIssues is the reference stamp.
	want := listStampIssues(t, child)[child].LatestRun
	if want == nil {
		t.Fatal("ListIssues returned no latest_run stamp for the parity child")
	}

	// GetIssue
	var detail IssueResponse
	testutil.Call(t, testHandler.GetIssue, testutil.WithURLParams(
		newRequest(http.MethodGet, "/api/issues/"+child, nil), "id", child,
	)).Want(http.StatusOK).JSON(&detail)
	if diff := stampDiff(want, detail.LatestRun); diff != "" {
		t.Errorf("GetIssue stamp diverges from ListIssues: %s", diff)
	}

	// ListChildIssues
	var childList struct {
		Issues []IssueResponse `json:"issues"`
	}
	testutil.Call(t, testHandler.ListChildIssues, testutil.WithURLParams(
		newRequest(http.MethodGet, "/api/issues/"+parent+"/children", nil), "id", parent,
	)).Want(http.StatusOK).JSON(&childList)
	if got := findIssueStamp(childList.Issues, child); got == nil {
		t.Error("ListChildIssues: child missing latest_run stamp")
	} else if diff := stampDiff(want, got); diff != "" {
		t.Errorf("ListChildIssues stamp diverges from ListIssues: %s", diff)
	}

	// ListChildrenByParents
	var childrenByParents struct {
		Issues []IssueResponse `json:"issues"`
	}
	testutil.Call(t, testHandler.ListChildrenByParents, newRequest(
		http.MethodGet,
		"/api/issues/children?workspace_id="+testWorkspaceID+"&parent_ids="+parent, nil,
	)).Want(http.StatusOK).JSON(&childrenByParents)
	if got := findIssueStamp(childrenByParents.Issues, child); got == nil {
		t.Error("ListChildrenByParents: child missing latest_run stamp")
	} else if diff := stampDiff(want, got); diff != "" {
		t.Errorf("ListChildrenByParents stamp diverges from ListIssues: %s", diff)
	}

	// UpdateIssue
	var updated IssueResponse
	testutil.Call(t, testHandler.UpdateIssue, testutil.WithURLParams(
		newRequest(http.MethodPut, "/api/issues/"+child, map[string]any{"title": "stamp parity child updated"}),
		"id", child,
	)).Want(http.StatusOK).JSON(&updated)
	if diff := stampDiff(want, updated.LatestRun); diff != "" {
		t.Errorf("UpdateIssue stamp diverges from ListIssues: %s", diff)
	}
}

func findIssueStamp(issues []IssueResponse, id string) *IssueRunStamp {
	for i := range issues {
		if issues[i].ID == id {
			return issues[i].LatestRun
		}
	}
	return nil
}

func stampDiff(want, got *IssueRunStamp) string {
	if want == nil || got == nil {
		return fmt.Sprintf("want=%+v got=%+v", want, got)
	}
	if want.TierID != got.TierID || want.TierName != got.TierName ||
		want.TierExplicit != got.TierExplicit || want.TierParked != got.TierParked ||
		want.ModelOverride != got.ModelOverride || want.RuntimeID != got.RuntimeID {
		return fmt.Sprintf("want=%+v got=%+v", *want, *got)
	}
	return ""
}
