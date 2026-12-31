package handler

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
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

func buildIssueTableHierarchyQuery(
	cte string,
	compiled issueTableSQL,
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
	if compiled.statusPredicate != "" {
		ancestorPredicates = append(ancestorPredicates, compiled.statusPredicate)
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

func appendRelatedIssueEnrichmentInputs(
	scannedRelated []scannedIssueTableRow,
	issueIDs, originals, blockerPageIDs []pgtype.UUID,
) ([]pgtype.UUID, []pgtype.UUID, []pgtype.UUID) {
	for _, row := range scannedRelated {
		issueIDs = append(issueIDs, row.issue.ID)
		originals = appendDuplicateOriginal(originals, row.issue.Status, row.issue.DuplicateOfIssueID)
		blockerPageIDs = append(blockerPageIDs, row.issue.ID)
	}
	return issueIDs, originals, blockerPageIDs
}

func buildRelatedIssueTableRows(
	includeHierarchy bool,
	scannedRelated []scannedIssueTableRow,
	buildRow func(scannedIssueTableRow) issueTableRowResponse,
) *[]issueTableRowResponse {
	if !includeHierarchy {
		return nil
	}
	relatedRows := make([]issueTableRowResponse, len(scannedRelated))
	for index, row := range scannedRelated {
		relatedRows[index] = buildRow(row)
	}
	return &relatedRows
}

func appendRelatedIssueRunStampPtrs(
	rowPtrs []*IssueResponse,
	relatedRowsPtr *[]issueTableRowResponse,
) []*IssueResponse {
	if relatedRowsPtr == nil {
		return rowPtrs
	}
	relatedRows := *relatedRowsPtr
	for index := range relatedRows {
		rowPtrs = append(rowPtrs, &relatedRows[index].Issue)
	}
	return rowPtrs
}
