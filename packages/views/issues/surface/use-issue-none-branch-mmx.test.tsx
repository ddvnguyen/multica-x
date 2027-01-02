// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { ApiClient, ApiError, setApiInstance } from "@multica/core/api";
import { useUpdateIssue } from "@multica/core/issues/mutations";
import type { Issue, IssueTableRowsRequest, IssueTableRowsResponse } from "@multica/core/types";
import { useIssueNoneBranch } from "./use-issue-none-branch";

const query = {
  scope: { kind: "workspace" as const },
  filters: {},
  sort: { field: "position" as const, direction: "asc" as const },
};

const issue = (id: string, extra: Partial<Issue> = {}) =>
  ({
    id,
    title: "old",
    status: "todo",
    revision: 1,
    updated_at: "2026-01-01T00:00:00Z",
    parent_issue_id: null,
    ...extra,
  }) as Issue;

const response = (extra: Partial<IssueTableRowsResponse> = {}): IssueTableRowsResponse => ({
  query_fingerprint: "fp",
  group_key: null,
  parent_id: null,
  total: 1,
  branch_total: 1,
  next_cursor: null,
  rows: [{ issue: issue("child", { parent_issue_id: "parent" }), direct_child_count: 0 }],
  ...extra,
});

function mount(api: ApiClient) {
  setApiInstance(api);
  const qc = new QueryClient();
  const hook = renderHook(
    () => ({
      branch: useIssueNoneBranch({ wsId: "ws", query, includeHierarchy: true, enabled: true }),
      update: useUpdateIssue(),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={qc}>{children}</QueryClientProvider>
      ),
    },
  );
  return hook;
}

vi.mock("@multica/core/hooks", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/hooks")>()),
  useWorkspaceId: () => "ws",
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe("useIssueNoneBranch inline hierarchy", () => {
  it("keeps an optimistic edit on a related row across rerenders", async () => {
    const api = new ApiClient("http://synthetic");
    vi.spyOn(api, "listIssueTableRows").mockResolvedValue(
      response({ related_rows: [{ issue: issue("parent"), direct_child_count: 0 }] }),
    );
    // Never settles: only the optimistic patch can change what is shown.
    vi.spyOn(api, "updateIssue").mockReturnValue(new Promise<Issue>(() => {}));
    const { result, rerender } = mount(api);
    await waitFor(() => expect(result.current.branch.page.relatedIssues?.[0]?.title).toBe("old"));

    act(() => result.current.update.mutate({ id: "parent", title: "new" }));
    await waitFor(() => expect(result.current.branch.page.relatedIssues?.[0]?.title).toBe("new"));
    rerender();
    await act(() => new Promise<void>((resolve) => setTimeout(resolve, 20)));

    expect(result.current.branch.page.relatedIssues?.[0]?.title).toBe("new");
  });

  it("retries without include_hierarchy when the server rejects the field", async () => {
    const api = new ApiClient("http://synthetic");
    const list = vi
      .spyOn(api, "listIssueTableRows")
      .mockImplementation(async (request: IssueTableRowsRequest) => {
        if (request.include_hierarchy) {
          throw new ApiError(
            'invalid issue table query: json: unknown field "include_hierarchy"',
            400,
            "Bad Request",
          );
        }
        return response();
      });
    const { result } = mount(api);

    await waitFor(() => expect(result.current.branch.issues).toHaveLength(1));
    expect(result.current.branch.page.relatedIssues).toBeUndefined();
    expect(result.current.branch.page.isError).toBeFalsy();
    expect(list).toHaveBeenCalledTimes(2);
  });
});
