import type { Issue, IssueTableRowsResponse } from "../types";

type TableRowEntry = IssueTableRowsResponse["rows"][number];

export function patchTableRowCache(
  page: IssueTableRowsResponse,
  predicate: (issue: Issue) => boolean,
  transform: (issue: Issue) => Issue,
): IssueTableRowsResponse | null {
  const inRows = page.rows.some((row) => predicate(row.issue));
  const inRelated = !!page.related_rows?.some((row) => predicate(row.issue));
  if (!inRows && !inRelated) return null;
  const patchRow = (row: TableRowEntry) =>
    predicate(row.issue) ? { ...row, issue: transform(row.issue) } : row;
  return {
    ...page,
    ...(inRows ? { rows: page.rows.map(patchRow) } : {}),
    ...(inRelated && page.related_rows ? { related_rows: page.related_rows.map(patchRow) } : {}),
  };
}

export function applyTableRowIssueChange(
  data: IssueTableRowsResponse,
  id: string,
  acceptCurrent: (issue: Issue) => boolean,
  patch: Partial<Issue>,
): { nextData: IssueTableRowsResponse; found: Issue } | null {
  let found: Issue | undefined;
  const patchRow = (row: TableRowEntry) => {
    if (row.issue.id !== id || !acceptCurrent(row.issue)) return row;
    found = row.issue;
    return { ...row, issue: { ...row.issue, ...patch } };
  };
  const rows = data.rows.map(patchRow);
  const relatedRows = data.related_rows?.map(patchRow);
  if (!found) return null;
  return {
    found,
    nextData: {
      ...data,
      rows,
      ...(relatedRows !== undefined ? { related_rows: relatedRows } : {}),
    },
  };
}

export function allTableRowIssues(data: IssueTableRowsResponse): Issue[] {
  const primary = data.rows.map((row) => row.issue);
  return data.related_rows?.length
    ? [...primary, ...data.related_rows.map((row) => row.issue)]
    : primary;
}

export function findTableRowIssue(
  cache: IssueTableRowsResponse,
  issueId: string,
): Issue | undefined {
  return (
    cache.rows.find((row) => row.issue.id === issueId)?.issue ??
    cache.related_rows?.find((row) => row.issue.id === issueId)?.issue
  );
}

export function anyTableRowMatches(
  data: IssueTableRowsResponse,
  predicate: (issue: Issue) => boolean,
): boolean {
  return (
    data.rows.some((row) => predicate(row.issue)) ||
    !!data.related_rows?.some((row) => predicate(row.issue))
  );
}
