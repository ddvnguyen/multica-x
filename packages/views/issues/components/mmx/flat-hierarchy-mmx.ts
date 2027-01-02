import type { Issue, IssueStatus } from "@multica/core/types";
import { withChildren, withParents } from "../list-tree";

export function mergeServerRelatedIssues(
  issues: Issue[],
  relatedIssues: Issue[] | undefined,
  visibleStatuses: readonly IssueStatus[],
): Issue[] {
  if (!relatedIssues || relatedIssues.length === 0) return issues;
  const visibleRelated = relatedIssues.filter((issue) => visibleStatuses.includes(issue.status));
  const withAncestors = withParents(issues, visibleRelated);
  const ancestorIds = new Set(withAncestors.map((issue) => issue.id));
  const relatedChildren = visibleRelated.filter(
    (issue) => issue.parent_issue_id !== null && ancestorIds.has(issue.parent_issue_id),
  );
  return withChildren(withAncestors, relatedChildren);
}
