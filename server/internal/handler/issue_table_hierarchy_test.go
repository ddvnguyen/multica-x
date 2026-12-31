package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/projectaccess"
	"github.com/multica-ai/multica/server/internal/testutil"
)

type countingTxStarter struct {
	inner txStarter
	txs   *int
}

func (s countingTxStarter) Begin(ctx context.Context) (pgx.Tx, error) {
	*s.txs = *s.txs + 1
	return s.inner.Begin(ctx)
}

func decodeTestIssueTableCursor(t *testing.T, encoded *string) issueTableCursor {
	t.Helper()
	if encoded == nil || *encoded == "" {
		t.Fatal("expected non-empty next_cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(*encoded)
	if err != nil {
		t.Fatalf("decode cursor: %v", err)
	}
	var cursor issueTableCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		t.Fatalf("unmarshal cursor: %v", err)
	}
	return cursor
}

func relatedIDSet(rows *[]issueTableRowResponse) map[string]bool {
	out := make(map[string]bool)
	if rows == nil {
		return out
	}
	for _, row := range *rows {
		out[row.Issue.ID] = true
	}
	return out
}

func TestIssueTableRowsIncludeHierarchyReturnsAncestorsAndChildrenInOneTransaction(t *testing.T) {
	wsID := dbfx.Workspace(t, "inline hierarchy ws", fmt.Sprintf("inline-hier-%d", time.Now().UnixNano()))
	dbfx.Member(t, wsID, testUserID, "owner")
	fx := testutil.New(testPool, wsID, testUserID)

	// Build a 4-level chain: greatGP -> gp -> parent -> child.
	// Put child on page 1 (position 1) and ancestors on page 2 (positions 10..12).
	// Also put an unloaded sibling under parent (position 13), and a page-1 parent
	// (position 2) with an unloaded child (position 14).
	greatGP := fx.Issue(t, "Great Grandparent", testutil.Cols{"status": "todo", "position": 12.0})
	gp := fx.Issue(t, "Grandparent", testutil.Cols{"status": "todo", "position": 11.0, "parent_issue_id": greatGP})
	parent := fx.Issue(t, "Parent", testutil.Cols{"status": "in_progress", "position": 10.0, "parent_issue_id": gp})
	childOnPage1 := fx.Issue(t, "Child On Page 1", testutil.Cols{"status": "todo", "position": 1.0, "parent_issue_id": parent})
	siblingUnloaded := fx.Issue(t, "Sibling Unloaded", testutil.Cols{"status": "todo", "position": 13.0, "parent_issue_id": parent})

	parentOnPage1 := fx.Issue(t, "Parent On Page 1", testutil.Cols{"status": "todo", "position": 2.0})
	childOfPage1Parent := fx.Issue(t, "Child Of Page 1 Parent", testutil.Cols{"status": "todo", "position": 14.0, "parent_issue_id": parentOnPage1})

	// Attach labels to both a primary row and a related row to verify unified enrichment.
	labelID := fx.Insert(t, "issue_label", testutil.Cols{"workspace_id": wsID, "name": "hier-label", "color": "#3b82f6"})
	fx.InsertNoID(t, "issue_to_label", testutil.Cols{"issue_id": childOnPage1, "label_id": labelID}, "issue_id = $1", childOnPage1)
	fx.InsertNoID(t, "issue_to_label", testutil.Cols{"issue_id": parent, "label_id": labelID}, "issue_id = $1", parent)

	baseReq := issueTableRowsRequest{
		Query: issueTableQuerySpec{
			Scope: issueTableScope{Kind: "workspace"},
			Sort:  issueTableSortRequest{Field: "position", Direction: "asc"},
		},
		Group:     issueTableGroupSpec{Kind: "none"},
		Hierarchy: issueTableHierarchyRequest{Enabled: false},
		Page:      issueTablePageRequest{Limit: 2},
	}

	callRows := func(h *Handler, reqBody issueTableRowsRequest) *testutil.Response {
		req := newRequest(http.MethodPost, "/api/issues/table/rows", reqBody)
		req.Header.Set("X-Workspace-ID", wsID)
		return testutil.Call(t, h.ListIssueTableRows, req)
	}

	// Flat request (include_hierarchy: false).
	var flatResp issueTableRowsResponse
	callRows(testHandler, baseReq).Want(http.StatusOK).JSON(&flatResp)
	if flatResp.RelatedRows != nil {
		t.Fatalf("expected related_rows to be omitted when include_hierarchy=false, got %d rows", len(*flatResp.RelatedRows))
	}

	// Hierarchy request (include_hierarchy: true) with transaction counter.
	txCount := 0
	countingHandler := *testHandler
	countingHandler.TxStarter = countingTxStarter{inner: testHandler.TxStarter, txs: &txCount}

	hierReq := baseReq
	hierReq.IncludeHierarchy = true
	var hierResp issueTableRowsResponse
	callRows(&countingHandler, hierReq).Want(http.StatusOK).JSON(&hierResp)

	if txCount != 1 {
		t.Fatalf("expected exactly 1 snapshot transaction, got %d", txCount)
	}
	if hierResp.Total != flatResp.Total || hierResp.BranchTotal != flatResp.BranchTotal {
		t.Fatalf("totals mismatch: hier=(total=%d,branch=%d) flat=(total=%d,branch=%d)",
			hierResp.Total, hierResp.BranchTotal, flatResp.Total, flatResp.BranchTotal)
	}
	if len(hierResp.Rows) != len(flatResp.Rows) {
		t.Fatalf("primary row count mismatch: hier=%d flat=%d", len(hierResp.Rows), len(flatResp.Rows))
	}
	for i := range flatResp.Rows {
		if hierResp.Rows[i].Issue.ID != flatResp.Rows[i].Issue.ID {
			t.Fatalf("primary row[%d] mismatch: hier=%s flat=%s", i, hierResp.Rows[i].Issue.ID, flatResp.Rows[i].Issue.ID)
		}
	}

	flatCursor := decodeTestIssueTableCursor(t, flatResp.NextCursor)
	hierCursor := decodeTestIssueTableCursor(t, hierResp.NextCursor)
	if flatCursor.QueryFingerprint != hierCursor.QueryFingerprint {
		t.Fatalf("cursor query fingerprint diverged: flat=%s hier=%s", flatCursor.QueryFingerprint, hierCursor.QueryFingerprint)
	}
	if flatCursor.RowID != hierCursor.RowID || flatCursor.RowCreatedAt != hierCursor.RowCreatedAt {
		t.Fatalf("cursor keyset diverged: flat=%+v hier=%+v", flatCursor, hierCursor)
	}
	if flatCursor.BranchIdentity == hierCursor.BranchIdentity {
		t.Fatalf("expected distinct branch identity for include_hierarchy=true, both were %q", flatCursor.BranchIdentity)
	}

	// Verify related_rows contents: parent (L1), gp (L2), siblingUnloaded (child of L1), childOfPage1Parent (child of page row).
	// greatGP (L3) must NOT be included.
	if hierResp.RelatedRows == nil {
		t.Fatal("expected related_rows to be present when include_hierarchy=true")
	}
	gotRelated := relatedIDSet(hierResp.RelatedRows)
	for _, wantID := range []string{parent, gp, siblingUnloaded, childOfPage1Parent} {
		if !gotRelated[wantID] {
			t.Fatalf("expected related_rows to include %s, got %v", wantID, gotRelated)
		}
	}
	if gotRelated[greatGP] {
		t.Fatalf("expected great-grandparent (L3) %s to be excluded from related_rows", greatGP)
	}
	if gotRelated[childOnPage1] || gotRelated[parentOnPage1] {
		t.Fatalf("expected primary page rows not to be duplicated in related_rows, got %v", gotRelated)
	}

	// Verify labels were enriched on both primary and related rows.
	if hierResp.Rows[0].Issue.Labels == nil || len(*hierResp.Rows[0].Issue.Labels) != 1 {
		t.Fatalf("expected primary row label enrichment, got %+v", hierResp.Rows[0].Issue.Labels)
	}
	foundParentLabel := false
	for _, row := range *hierResp.RelatedRows {
		if row.Issue.ID == parent && row.Issue.Labels != nil && len(*row.Issue.Labels) == 1 && (*row.Issue.Labels)[0].ID == labelID {
			foundParentLabel = true
		}
	}
	if !foundParentLabel {
		t.Fatal("expected related parent row to have hydrated labels")
	}

	// Verify cursor pagination works with include_hierarchy=true.
	page2Req := hierReq
	page2Req.Page.Cursor = hierResp.NextCursor
	var page2Resp issueTableRowsResponse
	callRows(testHandler, page2Req).Want(http.StatusOK).JSON(&page2Resp)
	if len(page2Resp.Rows) != 2 {
		t.Fatalf("expected 2 rows on page 2, got %d", len(page2Resp.Rows))
	}

	// Verify mixing cursors between include_hierarchy=true and false returns HTTP 409.
	mismatchReq := baseReq
	mismatchReq.Page.Cursor = hierResp.NextCursor
	callRows(testHandler, mismatchReq).Want(http.StatusConflict)

	mismatchReq2 := hierReq
	mismatchReq2.Page.Cursor = flatResp.NextCursor
	callRows(testHandler, mismatchReq2).Want(http.StatusConflict)
}

func TestIssueTableRowsIncludeHierarchyRespectsHiddenProjectsStatusesAndFilters(t *testing.T) {
	wsID := dbfx.Workspace(t, "inline hierarchy vis ws", fmt.Sprintf("inline-hier-vis-%d", time.Now().UnixNano()))
	dbfx.Member(t, wsID, testUserID, "owner")
	outsider := dbfx.User(t, fmt.Sprintf("hier-outsider-%d@example.com", time.Now().UnixNano()), "Hier Outsider")
	dbfx.Member(t, wsID, outsider, "member")
	fx := testutil.New(testPool, wsID, testUserID)

	visibleProject := fx.Project(t, "Visible Project")
	privateProject := fx.Project(t, "Private Project", testutil.Cols{"visibility": projectaccess.VisibilityPrivate})

	// Chain 1: privateGP (visible project) -> privateParent (hidden private project) -> visibleChild (visible project).
	// For outsider, privateParent is hidden, so neither privateParent nor privateGP should appear in related_rows.
	privateGP := fx.Issue(t, "GP Above Private", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 20.0})
	privateParent := fx.Issue(t, "Hidden Project Parent", testutil.Cols{"project_id": privateProject, "status": "todo", "priority": "high", "position": 19.0, "parent_issue_id": privateGP})
	visibleChild := fx.Issue(t, "Visible Child Of Hidden Parent", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 1.0, "parent_issue_id": privateParent})

	// Chain 2: doneGP (todo) -> doneParent (done) -> activeChild (todo).
	// When filtering statuses=["todo"], doneParent is excluded and doneGP is not reached.
	doneGP := fx.Issue(t, "GP Above Done", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 22.0})
	doneParent := fx.Issue(t, "Done Parent", testutil.Cols{"project_id": visibleProject, "status": "done", "priority": "high", "position": 21.0, "parent_issue_id": doneGP})
	activeChild := fx.Issue(t, "Active Child Of Done Parent", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 2.0, "parent_issue_id": doneParent})

	// Chain 3: visibleParent (todo, low priority — still a visible ancestor!) on page 2 with two unloaded children:
	// one high priority ("Zebra") and one high priority ("Alpha"), plus one low priority ("Excluded Low").
	// Under filters.priorities=["high"] and sort title DESC:
	// - visibleParent IS included as an ancestor of childHigh1 (ancestors only check workspace/project/status visibility)
	// - "Zebra" and "Alpha" are included in DESC order ("Zebra" before "Alpha")
	// - "Excluded Low" is excluded because sub-issues respect compiled.where.
	visibleParent := fx.Issue(t, "Visible Parent Low Priority", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "low", "position": 30.0})
	childHigh1 := fx.Issue(t, "MMM Child On Page", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 3.0, "parent_issue_id": visibleParent})
	childHighZ := fx.Issue(t, "ZZZ Child", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 31.0, "parent_issue_id": visibleParent})
	childHighA := fx.Issue(t, "AAA Child", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "high", "position": 32.0, "parent_issue_id": visibleParent})
	childLowExcluded := fx.Issue(t, "Low Priority Child", testutil.Cols{"project_id": visibleProject, "status": "todo", "priority": "low", "position": 33.0, "parent_issue_id": visibleParent})

	reqBody := issueTableRowsRequest{
		Query: issueTableQuerySpec{
			Scope: issueTableScope{Kind: "workspace"},
			Filters: issueTableFiltersRequest{
				Statuses:   []string{"todo"},
				Priorities: []string{"high"},
			},
			Sort: issueTableSortRequest{Field: "position", Direction: "asc"},
		},
		Group:            issueTableGroupSpec{Kind: "none"},
		Hierarchy:        issueTableHierarchyRequest{Enabled: false},
		IncludeHierarchy: true,
		Page:             issueTablePageRequest{Limit: 3},
	}

	req := asUser(newRequest(http.MethodPost, "/api/issues/table/rows", reqBody), outsider)
	req.Header.Set("X-Workspace-ID", wsID)
	var resp issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows, req).Want(http.StatusOK).JSON(&resp)

	if len(resp.Rows) != 3 {
		t.Fatalf("expected 3 primary rows, got %d", len(resp.Rows))
	}
	if resp.Rows[0].Issue.ID != visibleChild || resp.Rows[1].Issue.ID != activeChild || resp.Rows[2].Issue.ID != childHigh1 {
		t.Fatalf("unexpected primary rows: %s, %s, %s", resp.Rows[0].Issue.ID, resp.Rows[1].Issue.ID, resp.Rows[2].Issue.ID)
	}

	gotRelated := relatedIDSet(resp.RelatedRows)
	for _, excluded := range []string{privateParent, privateGP, doneParent, doneGP, childLowExcluded} {
		if gotRelated[excluded] {
			t.Fatalf("expected %s to be excluded from related_rows, got %v", excluded, gotRelated)
		}
	}
	for _, included := range []string{visibleParent, childHighZ, childHighA} {
		if !gotRelated[included] {
			t.Fatalf("expected %s to be included in related_rows, got %v", included, gotRelated)
		}
	}

	// Verify sub-issues follow query.sort (title DESC -> ZZZ before AAA).
	sortReqBody := reqBody
	sortReqBody.Query.Sort = issueTableSortRequest{Field: "title", Direction: "desc"}
	sortReqBody.Page.Limit = 1
	// Only "ZZZ Child" is on page 1 under title DESC; "MMM Child On Page" and "AAA Child" are related children of visibleParent.
	sortReq := asUser(newRequest(http.MethodPost, "/api/issues/table/rows", sortReqBody), outsider)
	sortReq.Header.Set("X-Workspace-ID", wsID)
	var sortResp issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows, sortReq).Want(http.StatusOK).JSON(&sortResp)

	if sortResp.RelatedRows == nil {
		t.Fatal("expected related_rows in sorted response")
	}
	var childOrder []string
	for _, row := range *sortResp.RelatedRows {
		if row.Issue.ID == childHigh1 || row.Issue.ID == childHighA {
			childOrder = append(childOrder, row.Issue.ID)
		}
	}
	if len(childOrder) != 2 || childOrder[0] != childHigh1 || childOrder[1] != childHighA {
		t.Fatalf("expected related children sorted by title DESC [%s, %s], got %v", childHigh1, childHighA, childOrder)
	}

	// Verify negated status filter (exclude "done") also excludes doneParent.
	negReqBody := reqBody
	negReqBody.Query.Filters = issueTableFiltersRequest{
		Statuses:   []string{"done"},
		Negate:     []string{"statuses"},
		Priorities: []string{"high"},
	}
	negReq := asUser(newRequest(http.MethodPost, "/api/issues/table/rows", negReqBody), outsider)
	negReq.Header.Set("X-Workspace-ID", wsID)
	var negResp issueTableRowsResponse
	testutil.Call(t, testHandler.ListIssueTableRows, negReq).Want(http.StatusOK).JSON(&negResp)
	negRelated := relatedIDSet(negResp.RelatedRows)
	if negRelated[doneParent] {
		t.Fatalf("expected negated status 'done' ancestor %s to be excluded", doneParent)
	}
	if !negRelated[visibleParent] {
		t.Fatalf("expected non-done ancestor %s to be included", visibleParent)
	}
}

func TestIssueTableRowsIncludeHierarchyRejectsInvalidCombinations(t *testing.T) {
	parentID := "00000000-0000-0000-0000-000000000001"
	groupKey := "todo"
	cases := []struct {
		name string
		req  issueTableRowsRequest
	}{
		{
			name: "non-none group kind",
			req: issueTableRowsRequest{
				Query:            issueTableQuerySpec{Scope: issueTableScope{Kind: "workspace"}},
				Group:            issueTableGroupSpec{Kind: "status"},
				GroupKey:         &groupKey,
				Hierarchy:        issueTableHierarchyRequest{Enabled: false},
				IncludeHierarchy: true,
			},
		},
		{
			name: "hierarchy enabled",
			req: issueTableRowsRequest{
				Query:            issueTableQuerySpec{Scope: issueTableScope{Kind: "workspace"}},
				Group:            issueTableGroupSpec{Kind: "none"},
				Hierarchy:        issueTableHierarchyRequest{Enabled: true},
				IncludeHierarchy: true,
			},
		},
		{
			name: "non-null parent_id",
			req: issueTableRowsRequest{
				Query:            issueTableQuerySpec{Scope: issueTableScope{Kind: "workspace"}},
				Group:            issueTableGroupSpec{Kind: "none"},
				Hierarchy:        issueTableHierarchyRequest{Enabled: false},
				ParentID:         &parentID,
				IncludeHierarchy: true,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := newRequest(http.MethodPost, "/api/issues/table/rows", tc.req)
			testutil.Call(t, testHandler.ListIssueTableRows, req).Want(http.StatusBadRequest)
		})
	}
}

// BenchmarkIssueTableRowsInlineHierarchy compares the single-request inline
// hierarchy endpoint against the legacy 3-tier waterfall on a seeded 50-issue
// ungrouped page with 10 missing parents, 5 missing grandparents, and 10
// parents with unloaded sub-issues.
func BenchmarkIssueTableRowsInlineHierarchy(b *testing.B) {
	wsID := dbfx.Workspace(b, "inline hierarchy bench", fmt.Sprintf("inline-hier-bench-%d", time.Now().UnixNano()))
	dbfx.Member(b, wsID, testUserID, "owner")
	fx := testutil.New(testPool, wsID, testUserID)

	// 5 missing grandparents (positions 200..204)
	gps := make([]string, 5)
	for i := range gps {
		gps[i] = fx.Issue(b, fmt.Sprintf("GP %d", i), testutil.Cols{"status": "todo", "position": float64(200 + i)})
	}
	// 10 missing parents (positions 100..109); first 5 point to gps[0..4]
	missingParents := make([]string, 10)
	for i := range missingParents {
		cols := testutil.Cols{"status": "todo", "position": float64(100 + i)}
		if i < len(gps) {
			cols["parent_issue_id"] = gps[i]
		}
		missingParents[i] = fx.Issue(b, fmt.Sprintf("Missing Parent %d", i), cols)
	}
	// 50 issues on page 1 (positions 1..50):
	// - issues 0..9: children of missingParents[0..9]
	// - issues 10..19: parents on page 1 that each have 3 unloaded children (positions 300..)
	// - issues 20..49: standalone issues
	incompletePageParents := make([]string, 10)
	for i := range 50 {
		cols := testutil.Cols{"status": "todo", "position": float64(i + 1)}
		if i < 10 {
			cols["parent_issue_id"] = missingParents[i]
		}
		id := fx.Issue(b, fmt.Sprintf("Page1 Issue %02d", i), cols)
		if i >= 10 && i < 20 {
			incompletePageParents[i-10] = id
		}
	}
	for pIdx, pID := range incompletePageParents {
		for c := range 3 {
			fx.Issue(b, fmt.Sprintf("Unloaded Child %d-%d", pIdx, c), testutil.Cols{
				"status":          "todo",
				"position":        float64(300 + pIdx*10 + c),
				"parent_issue_id": pID,
			})
		}
	}

	baseReq := issueTableRowsRequest{
		Query: issueTableQuerySpec{
			Scope: issueTableScope{Kind: "workspace"},
			Sort:  issueTableSortRequest{Field: "position", Direction: "asc"},
		},
		Group:     issueTableGroupSpec{Kind: "none"},
		Hierarchy: issueTableHierarchyRequest{Enabled: false},
		Page:      issueTablePageRequest{Limit: 50},
	}

	b.Run("inline_include_hierarchy", func(b *testing.B) {
		var totalTxs, totalReqs, totalBytes int64
		reqBody := baseReq
		reqBody.IncludeHierarchy = true
		b.ResetTimer()
		for range b.N {
			txCount := 0
			h := *testHandler
			h.TxStarter = countingTxStarter{inner: testHandler.TxStarter, txs: &txCount}
			req := newRequest(http.MethodPost, "/api/issues/table/rows", reqBody)
			req.Header.Set("X-Workspace-ID", wsID)
			w := httptest.NewRecorder()
			h.ListIssueTableRows(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			totalTxs += int64(txCount)
			totalReqs++
			totalBytes += int64(w.Body.Len())
		}
		b.StopTimer()
		b.ReportMetric(float64(totalReqs)/float64(b.N), "reqs/op")
		b.ReportMetric(float64(totalTxs)/float64(b.N), "txs/op")
		b.ReportMetric(float64(totalBytes)/float64(b.N), "resp_bytes/op")
	})

	b.Run("legacy_waterfall", func(b *testing.B) {
		var totalTxs, totalReqs, totalBytes int64
		b.ResetTimer()
		for range b.N {
			txCount := 0
			h := *testHandler
			h.TxStarter = countingTxStarter{inner: testHandler.TxStarter, txs: &txCount}

			// 1. Primary page request
			req := newRequest(http.MethodPost, "/api/issues/table/rows", baseReq)
			req.Header.Set("X-Workspace-ID", wsID)
			w := httptest.NewRecorder()
			h.ListIssueTableRows(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("page status=%d", w.Code)
			}
			totalReqs++
			totalBytes += int64(w.Body.Len())

			// 2. Tier 1 & Tier 2: GET /api/issues/:id for 10 missing parents + 5 missing grandparents
			for _, id := range append(append([]string(nil), missingParents...), gps...) {
				getReq := newRequest(http.MethodGet, "/api/issues/"+id+"?include=sub_issue_layout", nil)
				getReq.Header.Set("X-Workspace-ID", wsID)
				rctx := chi.NewRouteContext()
				rctx.URLParams.Add("id", id)
				getReq = getReq.WithContext(context.WithValue(getReq.Context(), chi.RouteCtxKey, rctx))
				gw := httptest.NewRecorder()
				h.GetIssue(gw, getReq)
				if gw.Code != http.StatusOK {
					b.Fatalf("GetIssue(%s) status=%d", id, gw.Code)
				}
				totalReqs++
				totalBytes += int64(gw.Body.Len())
			}

			// 3. Tier 3: POST /api/issues/table/rows per incomplete parent (10 parents)
			for _, pID := range incompletePageParents {
				pid := pID
				childReq := baseReq
				childReq.Hierarchy = issueTableHierarchyRequest{Enabled: true}
				childReq.ParentID = &pid
				childReq.Page = issueTablePageRequest{Limit: 100}
				cReq := newRequest(http.MethodPost, "/api/issues/table/rows", childReq)
				cReq.Header.Set("X-Workspace-ID", wsID)
				cw := httptest.NewRecorder()
				h.ListIssueTableRows(cw, cReq)
				if cw.Code != http.StatusOK {
					b.Fatalf("children(%s) status=%d", pID, cw.Code)
				}
				totalReqs++
				totalBytes += int64(cw.Body.Len())
			}

			totalTxs += int64(txCount)
		}
		b.StopTimer()
		b.ReportMetric(float64(totalReqs)/float64(b.N), "reqs/op")
		b.ReportMetric(float64(totalTxs)/float64(b.N), "txs/op")
		b.ReportMetric(float64(totalBytes)/float64(b.N), "resp_bytes/op")
	})
}
