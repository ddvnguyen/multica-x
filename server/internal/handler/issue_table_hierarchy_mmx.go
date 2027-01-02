package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	issueTableMaxRelatedChildrenPerParent = 100
	issueTableMaxRelatedRows              = 500
)

const issueTableSelectColumns = `i.id, i.workspace_id, i.title, i.description, i.status, i.priority,
       i.assignee_type, i.assignee_id, i.creator_type, i.creator_id, i.requester_user_id,
       i.parent_issue_id, i.position, i.start_date, i.due_date, i.created_at,
       i.updated_at, i.last_activity_at, i.number, i.project_id, i.metadata, i.stage, i.properties,
       i.revision, i.duplicate_of_issue_id`

type scannedIssueTableRow struct {
	issue      db.ListIssuesRow
	childCount int64
	sortKey    pgtype.Text
	isRelated  bool
}

func validateIssueTableIncludeHierarchy(w http.ResponseWriter, request issueTableRowsRequest) bool {
	if !request.IncludeHierarchy {
		return true
	}
	if request.Group.Kind != "none" {
		writeError(w, http.StatusBadRequest, "include_hierarchy requires group.kind=none")
		return false
	}
	if request.Hierarchy.Enabled {
		writeError(w, http.StatusBadRequest, "include_hierarchy cannot be combined with hierarchy.enabled=true")
		return false
	}
	if request.ParentID != nil {
		writeError(w, http.StatusBadRequest, "include_hierarchy cannot be combined with parent_id")
		return false
	}
	return true
}

func (h *Handler) queryIssueTableRowsWithHierarchy(w http.ResponseWriter, r *http.Request, request issueTableRowsRequest) (issueTableRowsResponse, bool) {
	baseHandler := h
	r, cancel := withIssueTableQueryTimeout(r)
	defer cancel()
	snapshot, tx, err := h.beginIssueTableSnapshot(r.Context())
	if err != nil {
		slog.Warn("ListIssueTableRows snapshot failed", append(logger.RequestAttrs(r), "error", err)...)
		writeIssueTableQueryFailure(w, r, "failed to start table query")
		return issueTableRowsResponse{}, false
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.Background())
		}
	}()
	h = snapshot
	limit, cursor, ok := normalizeIssueTablePage(w, request.Page)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	groupKey, ok := normalizeIssueTableGroupKey(w, request.Group, request.GroupKey)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	if !validateIssueTableIncludeHierarchy(w, request) {
		return issueTableRowsResponse{}, false
	}
	compiled, ok := h.compileIssueTableQuery(w, r, request.Query)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	if !issueTableCursorMatches(w, cursor, compiled.fingerprint, groupKey, request.ParentID) {
		return issueTableRowsResponse{}, false
	}
	branchIdentity := issueTableGroupIdentity(request.Group) + ":hierarchy=" + strconv.FormatBool(request.Hierarchy.Enabled) + ":include_hierarchy=true"
	if cursor != nil && cursor.BranchIdentity != branchIdentity {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "cursor_query_mismatch",
			"message": "cursor does not belong to this table branch",
		})
		return issueTableRowsResponse{}, false
	}
	group, ok := h.resolveIssueTableGroup(w, r, compiled.workspaceID, request.Group, true)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	args := append([]any(nil), compiled.args...)
	addArg := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	resolvedSort, ok := h.issueTableOrderBy(
		w,
		r,
		compiled.workspaceID,
		request.Query.Sort,
		addArg,
	)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	predicateKey := ""
	if groupKey != nil {
		predicateKey = *groupKey
	}
	groupPredicate, ok := group.predicate(w, predicateKey, addArg)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	cursorPredicate, ok := resolvedSort.cursorPredicate(w, cursor, addArg)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	limitRef := addArg(limit + 1)

	pagePredicate := fmt.Sprintf("(%s) AND (%s)", compiled.where, groupPredicate)
	cte := fmt.Sprintf(`WITH page AS MATERIALIZED (
  SELECT i.*, (%s)::text AS table_sort_key
  FROM issue i
  WHERE (%s) AND %s
  ORDER BY %s
  LIMIT %s
)`, resolvedSort.expression, pagePredicate, cursorPredicate, resolvedSort.orderBy(), limitRef)

	statusPredicate := ""
	if len(request.Query.Filters.Statuses) > 0 {
		predicate := fmt.Sprintf("i.status = ANY(%s::text[])", addArg(sortedUniqueStrings(request.Query.Filters.Statuses)))
		if issueTableContainsString(request.Query.Filters.Negate, "statuses") {
			statusPredicate = "(" + predicate + ") IS NOT TRUE"
		} else {
			statusPredicate = predicate
		}
	}

	query := buildIssueTableHierarchyQuery(cte, compiled, statusPredicate, resolvedSort, limit, addArg)

	rows, err := h.DB.Query(r.Context(), query, args...)
	if err != nil {
		slog.Warn("ListIssueTableRows query failed", append(logger.RequestAttrs(r), "error", err)...)
		writeIssueTableQueryFailure(w, r, "failed to list table rows")
		return issueTableRowsResponse{}, false
	}
	defer rows.Close()

	scanned := make([]scannedIssueTableRow, 0, limit+1)
	var scannedRelated []scannedIssueTableRow
	for rows.Next() {
		var row scannedIssueTableRow
		if err := rows.Scan(
			&row.issue.ID,
			&row.issue.WorkspaceID,
			&row.issue.Title,
			&row.issue.Description,
			&row.issue.Status,
			&row.issue.Priority,
			&row.issue.AssigneeType,
			&row.issue.AssigneeID,
			&row.issue.CreatorType,
			&row.issue.CreatorID,
			&row.issue.RequesterUserID,
			&row.issue.ParentIssueID,
			&row.issue.Position,
			&row.issue.StartDate,
			&row.issue.DueDate,
			&row.issue.CreatedAt,
			&row.issue.UpdatedAt,
			&row.issue.LastActivityAt,
			&row.issue.Number,
			&row.issue.ProjectID,
			&row.issue.Metadata,
			&row.issue.Stage,
			&row.issue.Properties,
			&row.issue.Revision,
			&row.issue.DuplicateOfIssueID,
			&row.childCount,
			&row.sortKey,
			&row.isRelated,
		); err != nil {
			writeIssueTableQueryFailure(w, r, "failed to list table rows")
			return issueTableRowsResponse{}, false
		}
		if row.isRelated {
			scannedRelated = append(scannedRelated, row)
		} else {
			scanned = append(scanned, row)
		}
	}
	if err := rows.Err(); err != nil {
		writeIssueTableQueryFailure(w, r, "failed to list table rows")
		return issueTableRowsResponse{}, false
	}
	rows.Close()

	var total int64
	if cursor == nil && request.Group.Kind == "none" && request.ParentID == nil {
		if err := h.DB.QueryRow(r.Context(), fmt.Sprintf("SELECT COUNT(*)::bigint FROM issue i WHERE %s", compiled.where), compiled.args...).Scan(&total); err != nil {
			slog.Warn("ListIssueTableRows total count failed", append(logger.RequestAttrs(r), "error", err)...)
			writeIssueTableQueryFailure(w, r, "failed to count table rows")
			return issueTableRowsResponse{}, false
		}
	}

	var nextCursor *string
	if len(scanned) > limit {
		scanned = scanned[:limit]
		last := scanned[len(scanned)-1]
		var sortValue *string
		if last.sortKey.Valid {
			value := last.sortKey.String
			sortValue = &value
		}
		nextCursor = encodeIssueTableCursor(issueTableCursor{
			Version:          1,
			QueryFingerprint: compiled.fingerprint,
			GroupKey:         groupKey,
			ParentID:         request.ParentID,
			BranchIdentity:   branchIdentity,
			SortValue:        sortValue,
			SortIsNull:       !last.sortKey.Valid,
			RowCreatedAt:     last.issue.CreatedAt.Time.UTC().Format(time.RFC3339Nano),
			RowID:            util.UUIDToString(last.issue.ID),
		})
	}

	if err := tx.Commit(r.Context()); err != nil {
		slog.Warn("ListIssueTableRows snapshot commit failed", append(logger.RequestAttrs(r), "error", err)...)
		writeIssueTableQueryFailure(w, r, "failed to finish table query")
		return issueTableRowsResponse{}, false
	}
	committed = true

	prefix := baseHandler.getIssuePrefix(r.Context(), compiled.workspaceID)
	totalEnriched := len(scanned) + len(scannedRelated)
	issueIDs := make([]pgtype.UUID, 0, totalEnriched)
	var originals []pgtype.UUID
	blockerPageIDs := make([]pgtype.UUID, 0, totalEnriched)
	for _, row := range scanned {
		issueIDs = append(issueIDs, row.issue.ID)
		originals = appendDuplicateOriginal(originals, row.issue.Status, row.issue.DuplicateOfIssueID)
		blockerPageIDs = append(blockerPageIDs, row.issue.ID)
	}
	for _, row := range scannedRelated {
		issueIDs = append(issueIDs, row.issue.ID)
		originals = appendDuplicateOriginal(originals, row.issue.Status, row.issue.DuplicateOfIssueID)
		blockerPageIDs = append(blockerPageIDs, row.issue.ID)
	}
	labelsByIssue := baseHandler.labelsByIssue(r.Context(), compiled.workspaceID, issueIDs)
	fillTableRow := baseHandler.newStatusCategoryFiller(r.Context(), compiled.workspaceID, compiled.hidden, originals, blockerPageIDs...)
	buildRow := func(row scannedIssueTableRow) issueTableRowResponse {
		issue := issueListRowToResponse(row.issue, prefix)
		fillTableRow(&issue)
		labels := labelsByIssue[issue.ID]
		if labels == nil {
			labels = []LabelResponse{}
		}
		issue.Labels = &labels
		return issueTableRowResponse{
			Issue:            issue,
			DirectChildCount: row.childCount,
		}
	}
	responseRows := make([]issueTableRowResponse, len(scanned))
	for index, row := range scanned {
		responseRows[index] = buildRow(row)
	}
	relatedRows := make([]issueTableRowResponse, len(scannedRelated))
	for index, row := range scannedRelated {
		relatedRows[index] = buildRow(row)
	}

	rowPtrs := make([]*IssueResponse, 0, totalEnriched)
	for index := range responseRows {
		rowPtrs = append(rowPtrs, &responseRows[index].Issue)
	}
	for index := range relatedRows {
		rowPtrs = append(rowPtrs, &relatedRows[index].Issue)
	}
	baseHandler.hydrateIssueRunStampPtrs(r.Context(), compiled.workspaceID, rowPtrs)

	response := issueTableRowsResponse{
		QueryFingerprint: compiled.fingerprint,
		GroupKey:         groupKey,
		ParentID:         request.ParentID,
		Total:            total,
		Rows:             responseRows,
		BranchTotal:      int64(len(responseRows)),
		NextCursor:       nextCursor,
		RelatedRows:      &relatedRows,
	}
	return response, true
}

func buildIssueTableHierarchyQuery(
	cte string,
	compiled issueTableSQL,
	statusPredicate string,
	resolvedSort resolvedIssueTableSort,
	limit int,
	addArg func(any) string,
) string {
	pageLimitRef := addArg(limit)
	maxChildrenRef := addArg(issueTableMaxRelatedChildrenPerParent)
	maxRelatedRef := addArg(issueTableMaxRelatedRows)
	ancestorPredicates := []string{"i.workspace_id = $1", mmxThreadExclusionPredicate}
	if compiled.hiddenProjectsRef != "" {
		ancestorPredicates = append(ancestorPredicates, hiddenProjectPredicate("i.project_id", compiled.hiddenProjectsRef))
	}
	if statusPredicate != "" {
		ancestorPredicates = append(ancestorPredicates, statusPredicate)
	}
	ancestorWhere := strings.Join(ancestorPredicates, " AND ")
	orderBy := resolvedSort.orderBy()
	return fmt.Sprintf(`%s,
page_window AS MATERIALIZED (
  SELECT %s
  FROM page i
  ORDER BY %s
  LIMIT %s
),
ancestors_l1 AS MATERIALIZED (
  SELECT %s
  FROM issue i
  WHERE i.id IN (
    SELECT DISTINCT p.parent_issue_id
    FROM page_window p
    WHERE p.parent_issue_id IS NOT NULL
      AND p.parent_issue_id <> p.id
  )
    AND NOT EXISTS (SELECT 1 FROM page_window pw WHERE pw.id = i.id)
    AND (%s)
),
ancestors_l2 AS MATERIALIZED (
  SELECT %s
  FROM issue i
  WHERE i.id IN (
    SELECT DISTINCT a1.parent_issue_id
    FROM ancestors_l1 a1
    WHERE a1.parent_issue_id IS NOT NULL
      AND a1.parent_issue_id <> a1.id
  )
    AND NOT EXISTS (SELECT 1 FROM page_window pw WHERE pw.id = i.id)
    AND NOT EXISTS (SELECT 1 FROM ancestors_l1 a1 WHERE a1.id = i.id)
    AND (%s)
),
related_parents AS MATERIALIZED (
  SELECT id FROM page_window
  UNION
  SELECT id FROM ancestors_l1
  UNION
  SELECT id FROM ancestors_l2
),
related_children AS (
  SELECT %s
  FROM (
    SELECT %s,
           ROW_NUMBER() OVER (PARTITION BY i.parent_issue_id ORDER BY %s) AS child_rank
    FROM issue i
    WHERE i.parent_issue_id IN (SELECT id FROM related_parents)
      AND (%s)
  ) i
  WHERE i.child_rank <= %s
    AND NOT EXISTS (SELECT 1 FROM page_window pw WHERE pw.id = i.id)
    AND NOT EXISTS (SELECT 1 FROM ancestors_l1 a1 WHERE a1.id = i.id)
    AND NOT EXISTS (SELECT 1 FROM ancestors_l2 a2 WHERE a2.id = i.id)
),
related_all AS (
  SELECT %s, 1 AS related_tier
  FROM ancestors_l1 i
  UNION ALL
  SELECT %s, 2 AS related_tier
  FROM ancestors_l2 i
  UNION ALL
  SELECT %s, 3 AS related_tier
  FROM related_children i
),
related_limited AS (
  SELECT %s,
         ROW_NUMBER() OVER (ORDER BY i.related_tier ASC, %s) AS row_seq
  FROM related_all i
  ORDER BY i.related_tier ASC, %s
  LIMIT %s
)
SELECT %s, i.direct_child_count, i.table_sort_key, i.is_related
FROM (
  SELECT %s,
         0::bigint AS direct_child_count,
         i.table_sort_key,
         FALSE AS is_related,
         ROW_NUMBER() OVER (ORDER BY %s) AS row_seq
  FROM page i
  UNION ALL
  SELECT %s,
         0::bigint AS direct_child_count,
         NULL::text AS table_sort_key,
         TRUE AS is_related,
         i.row_seq
  FROM related_limited i
) i
ORDER BY i.is_related ASC, i.row_seq ASC`,
		cte,
		issueTableSelectColumns, orderBy, pageLimitRef,
		issueTableSelectColumns, ancestorWhere,
		issueTableSelectColumns, ancestorWhere,
		issueTableSelectColumns, issueTableSelectColumns, orderBy, compiled.where, maxChildrenRef,
		issueTableSelectColumns, issueTableSelectColumns, issueTableSelectColumns,
		issueTableSelectColumns, orderBy, orderBy, maxRelatedRef,
		issueTableSelectColumns,
		issueTableSelectColumns, orderBy,
		issueTableSelectColumns,
	)
}
