import type { QueryClient, QueryKey } from "@tanstack/react-query";
import type { Issue, IssueTableRowsResponse } from "../types";
import { tableRowEntries } from "./cache-coordinator";

export function patchTableRelatedRows(
  qc: QueryClient,
  wsId: string,
  predicate: (issue: Issue) => boolean,
  transform: (issue: Issue) => Issue,
  patchable?: (key: QueryKey) => boolean,
): void {
  for (const [key, page] of tableRowEntries(qc, wsId)) {
    if (!page.related_rows?.some((row) => predicate(row.issue))) continue;
    if (patchable && !patchable(key)) continue;
    qc.setQueryData<IssueTableRowsResponse>(key, {
      ...page,
      related_rows: page.related_rows.map((row) =>
        predicate(row.issue) ? { ...row, issue: transform(row.issue) } : row,
      ),
    });
  }
}

export function findTableRelatedRowIssue(
  cache: IssueTableRowsResponse,
  issueId: string,
): Issue | undefined {
  return cache.related_rows?.find((row) => row.issue.id === issueId)?.issue;
}

export function anyTableRelatedRowMatches(
  data: IssueTableRowsResponse,
  predicate: (issue: Issue) => boolean,
): boolean {
  return !!data.related_rows?.some((row) => predicate(row.issue));
}
