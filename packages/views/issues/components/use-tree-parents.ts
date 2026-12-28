import { useQueries, type UseQueryResult } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { issueDetailOptions } from "@multica/core/issues/queries";
import type { Issue, IssueStatus } from "@multica/core/types";
import { missingParentIds, withParents } from "./list-tree";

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
  return withParents(family, grandparents.filter((p) => visibleStatuses.includes(p.status)));
}
