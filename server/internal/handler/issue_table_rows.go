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

type issueTableRowResponse struct {
	Issue            IssueResponse `json:"issue"`
	DirectChildCount int64         `json:"direct_child_count"`
}

type issueTableRowsResponse struct {
	QueryFingerprint string                   `json:"query_fingerprint"`
	GroupKey         *string                  `json:"group_key"`
	ParentID         *string                  `json:"parent_id"`
	Total            int64                    `json:"total"`
	Rows             []issueTableRowResponse  `json:"rows"`
	RelatedRows      *[]issueTableRowResponse `json:"related_rows,omitempty"`
	BranchTotal      int64                    `json:"branch_total"` // Current page size; retained for response compatibility.
	NextCursor       *string                  `json:"next_cursor"`
}

const issueTableSelectColumns = `i.id, i.workspace_id, i.title, i.description, i.status, i.priority,
       i.assignee_type, i.assignee_id, i.creator_type, i.creator_id, i.requester_user_id,
       i.parent_issue_id, i.position, i.start_date, i.due_date, i.created_at,
       i.updated_at, i.last_activity_at, i.number, i.project_id, i.metadata, i.stage, i.properties,
       i.revision, i.duplicate_of_issue_id`

type resolvedIssueTableSort struct {
	expression string
	direction  string
	castType   string
	nullsLast  bool
	idOnlyTie  bool
}

func (sort resolvedIssueTableSort) orderBy() string {
	orderBy := sort.expression + " " + strings.ToUpper(sort.direction)
	if sort.nullsLast {
		orderBy += " NULLS LAST"
	}
	if sort.idOnlyTie {
		return orderBy + ", i.id DESC"
	}
	return orderBy + ", i.created_at DESC, i.id DESC"
}

func (sort resolvedIssueTableSort) cursorPredicate(w http.ResponseWriter, cursor *issueTableCursor, addArg func(any) string) (string, bool) {
	if cursor == nil {
		return "TRUE", true
	}
	if cursor.RowID == "" {
		writeError(w, http.StatusBadRequest, "invalid cursor")
		return "", false
	}
	rowID, err := util.ParseUUID(cursor.RowID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid cursor")
		return "", false
	}
	idRef := addArg(rowID)
	tie := fmt.Sprintf("i.id < %s::uuid", idRef)
	if !sort.idOnlyTie {
		createdAt, err := time.Parse(time.RFC3339Nano, cursor.RowCreatedAt)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return "", false
		}
		createdRef := addArg(createdAt)
		tie = fmt.Sprintf("(i.created_at < %s::timestamptz OR (i.created_at = %s::timestamptz AND i.id < %s::uuid))", createdRef, createdRef, idRef)
	}
	if cursor.SortIsNull {
		if !sort.nullsLast || cursor.SortValue != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return "", false
		}
		return fmt.Sprintf("(%s IS NULL AND %s)", sort.expression, tie), true
	}
	if cursor.SortValue == nil {
		writeError(w, http.StatusBadRequest, "invalid cursor")
		return "", false
	}
	switch sort.castType {
	case "integer":
		if _, err := strconv.ParseInt(*cursor.SortValue, 10, 64); err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return "", false
		}
	case "double precision", "numeric":
		if _, err := strconv.ParseFloat(*cursor.SortValue, 64); err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return "", false
		}
	case "timestamptz":
		if _, err := time.Parse(time.RFC3339Nano, *cursor.SortValue); err != nil {
			if _, postgresErr := time.Parse("2006-01-02 15:04:05.999999999Z07", *cursor.SortValue); postgresErr != nil {
				writeError(w, http.StatusBadRequest, "invalid cursor")
				return "", false
			}
		}
	case "date":
		if _, err := time.Parse("2006-01-02", *cursor.SortValue); err != nil {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return "", false
		}
	}
	valueRef := addArg(*cursor.SortValue)
	valueExpr := fmt.Sprintf("%s::%s", valueRef, sort.castType)
	comparison := ">"
	if sort.direction == "desc" {
		comparison = "<"
	}
	predicate := fmt.Sprintf("(%s %s %s OR (%s = %s AND %s))", sort.expression, comparison, valueExpr, sort.expression, valueExpr, tie)
	if sort.expression == "i.position" {
		// The exact mixed-direction keyset predicate is not itself indexable.
		// This redundant lower bound lets PostgreSQL start the default position
		// index at the cursor instead of filtering every preceding index entry.
		predicate = fmt.Sprintf("(%s >= %s AND %s)", sort.expression, valueExpr, predicate)
	}
	if sort.nullsLast {
		predicate = fmt.Sprintf("(%s IS NULL OR %s)", sort.expression, predicate)
	}
	return predicate, true
}

func (h *Handler) issueTableOrderBy(
	w http.ResponseWriter,
	r *http.Request,
	workspaceID pgtype.UUID,
	sortRequest issueTableSortRequest,
	addArg func(any) string,
) (resolvedIssueTableSort, bool) {
	sortField := strings.TrimSpace(sortRequest.Field)
	if sortField == "" {
		sortField = "position"
	}
	resolved := resolvedIssueTableSort{
		expression: "i.position",
		direction:  "asc",
		castType:   "double precision",
	}
	switch sortField {
	case "position":
	case "title":
		resolved.expression = "i.title"
		resolved.castType = "text"
	case "created_at", "updated_at":
		resolved.expression = "i." + sortField
		resolved.castType = "timestamptz"
	case "last_activity":
		resolved.expression = "i.last_activity_at"
		resolved.castType = "timestamptz"
		resolved.nullsLast = true
		resolved.idOnlyTie = true
	case "start_date", "due_date":
		resolved.expression = "i." + sortField
		resolved.castType = "date"
		resolved.nullsLast = true
	case "status":
		expr, err := h.issueStatusSortExpression(r.Context(), workspaceID, addArg)
		if err != nil {
			slog.Warn("resolve table status sort failed", append(logger.RequestAttrs(r), "error", err)...)
			writeIssueTableQueryFailure(w, r, "failed to resolve table sort")
			return resolvedIssueTableSort{}, false
		}
		resolved.expression = expr
		resolved.castType = "integer"
	case "priority":
		resolved.expression = "CASE i.priority WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END"
		resolved.castType = "integer"
	default:
		expr, handled, err := h.propertySortExpr(r, util.UUIDToString(workspaceID), sortField)
		if !handled {
			writeError(w, http.StatusBadRequest, "invalid query.sort.field")
			return resolvedIssueTableSort{}, false
		}
		if err != nil {
			if strings.HasPrefix(err.Error(), "resolve sort property:") {
				slog.Warn("resolve table sort property failed", append(logger.RequestAttrs(r), "error", err)...)
				writeIssueTableQueryFailure(w, r, "failed to resolve table sort")
			} else {
				writeError(w, http.StatusBadRequest, err.Error())
			}
			return resolvedIssueTableSort{}, false
		}
		if expr != "" {
			resolved.expression = expr
			resolved.castType = "text"
			if strings.Contains(expr, "::numeric") {
				resolved.castType = "numeric"
			}
			resolved.nullsLast = true
		}
	}

	direction := strings.ToLower(strings.TrimSpace(sortRequest.Direction))
	if direction == "" {
		direction = "asc"
		if resolved.idOnlyTie {
			direction = "desc"
		}
	}
	if direction != "asc" && direction != "desc" {
		writeError(w, http.StatusBadRequest, "invalid query.sort.direction")
		return resolvedIssueTableSort{}, false
	}
	if sortField != "position" && resolved.expression != "i.position" {
		resolved.direction = direction
	}
	return resolved, true
}

func normalizeIssueTableGroupKey(w http.ResponseWriter, group issueTableGroupSpec, groupKey *string) (*string, bool) {
	if group.Kind == "none" {
		if groupKey != nil && strings.TrimSpace(*groupKey) != "" {
			writeError(w, http.StatusBadRequest, "group_key must be empty when group.kind=none")
			return nil, false
		}
		return nil, true
	}
	if groupKey == nil || strings.TrimSpace(*groupKey) == "" {
		writeError(w, http.StatusBadRequest, "group_key is required")
		return nil, false
	}
	normalized := strings.TrimSpace(*groupKey)
	return &normalized, true
}

func (h *Handler) ListIssueTableRows(w http.ResponseWriter, r *http.Request) {
	r = h.withListBlockerViewer(r)
	if h.DB == nil {
		writeError(w, http.StatusInternalServerError, "database is unavailable")
		return
	}
	var request issueTableRowsRequest
	if !decodeIssueTableJSON(w, r, &request) {
		return
	}
	response, ok := h.queryIssueTableRows(w, r, request)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// queryIssueTableRows runs one table rows request. On failure it has already
// written the error response and returns ok=false.
func (h *Handler) queryIssueTableRows(w http.ResponseWriter, r *http.Request, request issueTableRowsRequest) (issueTableRowsResponse, bool) {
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
	if request.IncludeHierarchy {
		if request.Group.Kind != "none" {
			writeError(w, http.StatusBadRequest, "include_hierarchy requires group.kind=none")
			return issueTableRowsResponse{}, false
		}
		if request.Hierarchy.Enabled {
			writeError(w, http.StatusBadRequest, "include_hierarchy cannot be combined with hierarchy.enabled=true")
			return issueTableRowsResponse{}, false
		}
		if request.ParentID != nil {
			writeError(w, http.StatusBadRequest, "include_hierarchy cannot be combined with parent_id")
			return issueTableRowsResponse{}, false
		}
	}
	if !request.Hierarchy.Enabled && request.ParentID != nil {
		writeError(w, http.StatusBadRequest, "parent_id requires hierarchy.enabled=true")
		return issueTableRowsResponse{}, false
	}
	compiled, ok := h.compileIssueTableQuery(w, r, request.Query)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	if !issueTableCursorMatches(w, cursor, compiled.fingerprint, groupKey, request.ParentID) {
		return issueTableRowsResponse{}, false
	}
	branchIdentity := issueTableGroupIdentity(request.Group) + ":hierarchy=" + strconv.FormatBool(request.Hierarchy.Enabled)
	if request.IncludeHierarchy {
		branchIdentity += ":include_hierarchy=true"
	}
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
	branchPredicate := "TRUE"
	if request.Hierarchy.Enabled {
		if request.ParentID == nil {
			// Keep parent membership as a scalar lookup. NOT EXISTS is equivalent
			// semantically, but PostgreSQL turns it into a full hash anti-join and
			// loses the ordered workspace index before LIMIT.
			branchPredicate = "i.parent_issue_id IS NULL OR (SELECT parent.id FROM membership parent WHERE parent.id = i.parent_issue_id) IS NULL"
		} else {
			parentUUID, err := util.ParseUUID(*request.ParentID)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid parent_id")
				return issueTableRowsResponse{}, false
			}
			parentRef := addArg(parentUUID)
			branchPredicate = fmt.Sprintf("i.parent_issue_id = %s::uuid AND EXISTS (SELECT 1 FROM membership parent WHERE parent.id = %s::uuid)", parentRef, parentRef)
		}
	}
	cursorPredicate, ok := resolvedSort.cursorPredicate(w, cursor, addArg)
	if !ok {
		return issueTableRowsResponse{}, false
	}
	limitRef := addArg(limit + 1)

	// Pick the requested page before computing hierarchy metadata. The old query
	// materialized every matching issue and aggregated every parent before LIMIT,
	// which made a 51-row page spill the entire workspace membership to disk.
	// NOT MATERIALIZED lets PostgreSQL push parent_id/id predicates into issue and
	// use the parent indexes for child branches and per-page child counts.
	ctePrefix := "WITH "
	pageSource := "issue"
	pagePredicate := fmt.Sprintf("(%s) AND (%s)", compiled.where, groupPredicate)
	if request.Hierarchy.Enabled {
		ctePrefix += fmt.Sprintf(`membership AS NOT MATERIALIZED (
  SELECT i.*
  FROM issue i
  WHERE %s AND (%s)
), `, compiled.where, groupPredicate)
		pageSource = "membership"
		pagePredicate = branchPredicate
	} else if group.kind == "compound" &&
		group.primary != nil &&
		group.primary.kind == "parent" &&
		group.secondaryFiltered {
		visibleKeys := group.secondaryValues
		if group.secondaryCategory {
			visibleKeys = nil
			for _, category := range group.secondaryValues {
				visibleKeys = append(visibleKeys, group.categoryKeysFor(category)...)
			}
		}
		visibleRef := addArg(visibleKeys)
		ctePrefix += fmt.Sprintf(`membership AS NOT MATERIALIZED (
  SELECT i.*
  FROM issue i
  WHERE %s
), promoted_parents AS (
  SELECT DISTINCT child.parent_issue_id AS id
  FROM membership child
  WHERE child.parent_issue_id IS NOT NULL
    AND child.status = ANY(%s::text[])
), `, compiled.where, visibleRef)
		pageSource = "membership"
		pagePredicate = fmt.Sprintf(`(%s) AND NOT (
  i.parent_issue_id IS NULL AND
  EXISTS (SELECT 1 FROM promoted_parents p WHERE p.id = i.id)
)`, groupPredicate)
	}
	cte := fmt.Sprintf(`%spage AS MATERIALIZED (
  SELECT i.*, (%s)::text AS table_sort_key
  FROM %s i
  WHERE (%s) AND %s
  ORDER BY %s
  LIMIT %s
)`, ctePrefix, resolvedSort.expression, pageSource, pagePredicate, cursorPredicate, resolvedSort.orderBy(), limitRef)
	childCountExpr := "0::bigint"
	if request.Hierarchy.Enabled {
		childCountExpr = "(SELECT COUNT(*)::bigint FROM membership child WHERE child.parent_issue_id = i.id)"
	}

	var query string
	if request.IncludeHierarchy {
		pageLimitRef := addArg(limit)
		maxChildrenRef := addArg(issueTableMaxRelatedChildrenPerParent)
		maxRelatedRef := addArg(issueTableMaxRelatedRows)
		ancestorPredicates := []string{"i.workspace_id = $1", mmxThreadExclusionPredicate}
		if compiled.hiddenProjectsRef != "" {
			ancestorPredicates = append(ancestorPredicates, hiddenProjectPredicate("i.project_id", compiled.hiddenProjectsRef))
		}
		if compiled.statusPredicate != "" {
			ancestorPredicates = append(ancestorPredicates, compiled.statusPredicate)
		}
		ancestorWhere := strings.Join(ancestorPredicates, " AND ")
		orderBy := resolvedSort.orderBy()
		query = fmt.Sprintf(`%s,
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
	} else {
		query = fmt.Sprintf(`%s
SELECT %s,
       %s AS direct_child_count, i.table_sort_key, FALSE AS is_related
FROM page i
ORDER BY %s`, cte, issueTableSelectColumns, childCountExpr, resolvedSort.orderBy())
	}

	rows, err := h.DB.Query(r.Context(), query, args...)
	if err != nil {
		slog.Warn("ListIssueTableRows query failed", append(logger.RequestAttrs(r), "error", err)...)
		writeIssueTableQueryFailure(w, r, "failed to list table rows")
		return issueTableRowsResponse{}, false
	}
	defer rows.Close()

	type scannedRow struct {
		issue      db.ListIssuesRow
		childCount int64
		sortKey    pgtype.Text
		isRelated  bool
	}
	scanned := make([]scannedRow, 0, limit+1)
	var scannedRelated []scannedRow
	for rows.Next() {
		var row scannedRow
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

	// Only the ungrouped root head consumes a query-wide total. Group headers
	// get their exact totals from /groups; child branches and continuation pages
	// must not pay for a full-membership COUNT.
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

	// The row window, optional root total and cursor are the authoritative snapshot. Commit
	// it before the best-effort display enrichment below: PostgreSQL aborts a
	// transaction after any statement error, so running getIssuePrefix or
	// labelsByIssue inside the snapshot would turn their intentionally tolerated
	// failures into a fatal Commit error for the entire page.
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
	// One Resolver and one originals read for the page — see
	// newStatusCategoryFiller. (MUL-6243, MUL-7349)
	fillTableRow := baseHandler.newStatusCategoryFiller(r.Context(), compiled.workspaceID, compiled.hidden, originals, blockerPageIDs...)
	buildRow := func(row scannedRow) issueTableRowResponse {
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
	var relatedRowsPtr *[]issueTableRowResponse
	if request.IncludeHierarchy {
		relatedRows := make([]issueTableRowResponse, len(scannedRelated))
		for index, row := range scannedRelated {
			relatedRows[index] = buildRow(row)
		}
		relatedRowsPtr = &relatedRows
	}

	// The web list and board render from this endpoint, not from GET
	// /api/issues, so the M-907 latest-run stamp must be hydrated here too —
	// one batched query per page, after the snapshot commit, like the list and
	// grouped paths.
	rowPtrs := make([]*IssueResponse, 0, totalEnriched)
	for index := range responseRows {
		rowPtrs = append(rowPtrs, &responseRows[index].Issue)
	}
	if relatedRowsPtr != nil {
		relatedRows := *relatedRowsPtr
		for index := range relatedRows {
			rowPtrs = append(rowPtrs, &relatedRows[index].Issue)
		}
	}
	baseHandler.hydrateIssueRunStampPtrs(r.Context(), compiled.workspaceID, rowPtrs)

	response := issueTableRowsResponse{
		QueryFingerprint: compiled.fingerprint,
		GroupKey:         groupKey,
		ParentID:         request.ParentID,
		Total:            total,
		Rows:             responseRows,
		RelatedRows:      relatedRowsPtr,
		BranchTotal:      int64(len(responseRows)),
		NextCursor:       nextCursor,
	}
	return response, true
}
