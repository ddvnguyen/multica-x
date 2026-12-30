import { useQueries, type UseQueryResult } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueDetailOptions, issueTableRowPageOptions } from "@multica/core/issues/queries";
import type {
  Issue,
  IssueStatus,
  IssueTableQuerySpec,
  IssueTableRowsResponse,
} from "@multica/core/types";
import { missingParentIds, parentsMissingChildren, withChildren, withParents } from "./list-tree";

const loadedIssues = (results: UseQueryResult<Issue, Error>[]) =>
  results.flatMap((result) => (result.data ? [result.data] : []));

/**
 * The ungrouped list is paged, so an older parent is often not on a loaded
 * page and its sub-issues would render as top-level rows. Fetch up to two
 * missing ancestor levels. A parent whose status the list hides stays hidden.
 */
export function useTreeParents(
  issues: Issue[],
  enabled: boolean,
  visibleStatuses: readonly IssueStatus[],
  query?: IssueTableQuerySpec,
  childProgress: ReadonlyMap<string, { total: number }> = new Map(),
): Issue[] {
  const wsId = useWorkspaceId();
  const parents = useQueries({
    queries: (enabled ? missingParentIds(issues) : []).map((id) => issueDetailOptions(wsId, id)),
    combine: loadedIssues,
  });
  const family = withParents(issues, parents.filter((p) => visibleStatuses.includes(p.status)));
  const grandparents = useQueries({
    queries: (enabled ? missingParentIds(family) : []).map((id) => issueDetailOptions(wsId, id)),
    combine: loadedIssues,
  });
  const tree = withParents(family, grandparents.filter((p) => visibleStatuses.includes(p.status)));
  return useTreeChildren(tree, enabled, query, childProgress);
}

const loadedChildren = (results: UseQueryResult<IssueTableRowsResponse, Error>[]) =>
  results.flatMap((result) => result.data?.rows.map((row) => row.issue) ?? []);

/**
 * The reverse case: a sub-issue on a later page is missing under a loaded
 * parent. Ask the server for that parent's sub-issues under the view's own
 * filters and sort, so nothing the view hides comes back.
 */
function useTreeChildren(
  issues: Issue[],
  enabled: boolean,
  query: IssueTableQuerySpec | undefined,
  childProgress: ReadonlyMap<string, { total: number }>,
): Issue[] {
  const wsId = useWorkspaceId();
  const children = useQueries({
    queries: (enabled && query ? parentsMissingChildren(issues, childProgress) : []).map((id) =>
      issueTableRowPageOptions(wsId, {
        query: query!,
        group: { kind: "none" },
        group_key: null,
        hierarchy: { enabled: true },
        parent_id: id,
        page: { limit: 100, cursor: null },
      }),
    ),
    combine: loadedChildren,
  });
  return withChildren(issues, children);
}
