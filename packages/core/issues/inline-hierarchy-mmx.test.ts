// @vitest-environment node
import { describe, it, expect, beforeEach } from "vitest";
import { QueryClient } from "@tanstack/react-query";
import { issueKeys } from "./queries";
import { onIssueUpdated } from "./ws-updaters";
import type { Issue, IssueTableRowsResponse } from "../types";

const WS_ID = "ws-1";
const ISSUE_ID = "issue-child-1";
const PARENT_ISSUE_ID = "issue-parent-1";

function makeIssue(overrides: Partial<Issue> = {}): Issue {
  return {
    id: ISSUE_ID,
    workspace_id: WS_ID,
    identifier: "MUL-1",
    number: 1,
    title: "Child Issue",
    description: null,
    status: "todo",
    priority: "none",
    assignee_type: null,
    assignee_id: null,
    creator_type: "member",
    creator_id: "user-1",
    parent_issue_id: PARENT_ISSUE_ID,
    project_id: null,
    stage: null,
    position: 0,
    start_date: null,
    due_date: null,
    labels: [],
    metadata: {},
    properties: {},
    revision: 1,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

describe("issueKeys.tableRows includeHierarchy", () => {
  const query = {
    scope: { kind: "workspace" as const },
    filters: {},
    sort: { field: "position" as const, direction: "asc" as const },
  };
  const group = { kind: "none" as const };

  it("keeps the existing key shape when includeHierarchy is false or omitted and isolates true", () => {
    const omitted = issueKeys.tableRows(WS_ID, query, group, null, false, null);
    const disabled = issueKeys.tableRows(WS_ID, query, group, null, false, null, false);
    const enabled = issueKeys.tableRows(WS_ID, query, group, null, false, null, true);

    expect(omitted).toEqual(disabled);
    expect(omitted[omitted.length - 1]).toEqual({ hierarchy: false, parentId: null });
    expect(enabled[enabled.length - 1]).toEqual({
      hierarchy: false,
      parentId: null,
      includeHierarchy: true,
    });
    expect(enabled).not.toEqual(omitted);
  });
});

describe("tableRows related_rows updates", () => {
  let qc: QueryClient;

  beforeEach(() => {
    qc = new QueryClient();
  });

  it("patches issues inside related_rows on WebSocket updates without dropping primary rows", () => {
    const hierKey = [
      ...issueKeys.tableRows(
        WS_ID,
        {
          scope: { kind: "workspace" },
          filters: {},
          sort: { field: "position", direction: "asc" },
        },
        { kind: "none" },
        null,
        false,
        null,
        true,
      ),
      "page",
      null,
    ] as const;

    const childIssue = makeIssue({ id: ISSUE_ID, parent_issue_id: PARENT_ISSUE_ID, revision: 1 });
    const parentIssue = makeIssue({
      id: PARENT_ISSUE_ID,
      identifier: "MUL-2",
      number: 2,
      parent_issue_id: null,
      title: "Old Parent Title",
      revision: 1,
    });

    qc.setQueryData<IssueTableRowsResponse>(hierKey, {
      query_fingerprint: "fp-1",
      group_key: null,
      parent_id: null,
      total: 1,
      branch_total: 1,
      next_cursor: null,
      rows: [{ issue: childIssue, direct_child_count: 0 }],
      related_rows: [{ issue: parentIssue, direct_child_count: 0 }],
    });

    onIssueUpdated(qc, WS_ID, {
      id: PARENT_ISSUE_ID,
      title: "Renamed Parent Title",
      revision: 2,
    });

    const updated = qc.getQueryData<IssueTableRowsResponse>(hierKey);
    expect(updated?.rows[0]?.issue.id).toBe(ISSUE_ID);
    expect(updated?.related_rows?.[0]?.issue.title).toBe("Renamed Parent Title");
    expect(updated?.related_rows?.[0]?.issue.revision).toBe(2);
  });
});
