// @vitest-environment jsdom

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ApiClient, setApiInstance } from "@multica/core/api";
import { createAuthStore, registerAuthStore } from "@multica/core/auth";
import { I18nProvider } from "@multica/core/i18n/react";
import { WorkspaceSlugProvider } from "@multica/core/paths";
import { workspaceKeys } from "@multica/core/workspace/queries";
import { ViewStoreProvider } from "@multica/core/issues/stores/view-store-context";
import {
  getIssueSurfaceViewStore,
  pruneIssueSurfaceViewStates,
} from "@multica/core/issues/stores/surface-view-store";
import type {
  Issue,
  IssueStatus,
  IssueTableQuerySpec,
  IssueTableRowsRequest,
  IssueTableRowsResponse,
} from "@multica/core/types";
import { NavigationProvider } from "../../navigation";
import { getTestResources } from "../../test/i18n";
import { IssueContextMenuProvider } from "../actions/issue-actions-context-menu";
import { useIssueNoneBranch } from "../surface/use-issue-none-branch";
import { ListView } from "./list-view";
import { buildListTreeRows, withChildren, withParents } from "./list-tree";

// Render Virtuoso rows synchronously in jsdom so we can inspect rendered order and nesting depth.
vi.mock("react-virtuoso", () => ({
  Virtuoso: ({ data, itemContent, components }: any) => (
    <div data-testid="virtuoso-list">
      {data.map((item: any, index: number) => (
        <div
          key={item.issue?.id ?? index}
          data-testid="tree-row"
          data-issue-id={item.issue?.id}
          data-depth={item.depth}
        >
          {itemContent(index, item)}
        </div>
      ))}
      {components?.Footer && <components.Footer />}
    </div>
  ),
}));

const WS_ID = "00000000-0000-4000-8000-000000000001";
const USER_ID = "00000000-0000-4000-8000-000000000002";

function makeIssue(
  id: string,
  title: string,
  overrides: Partial<Issue> = {},
): Issue {
  return {
    id,
    workspace_id: WS_ID,
    number: 1,
    identifier: `SYN-${id}`,
    title,
    description: null,
    status: "todo",
    priority: "none",
    position: 1,
    assignee_type: null,
    assignee_id: null,
    creator_type: "member",
    creator_id: USER_ID,
    parent_issue_id: null,
    project_id: null,
    stage: null,
    start_date: null,
    due_date: null,
    labels: [],
    metadata: {},
    properties: {},
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

const QUERY: IssueTableQuerySpec = {
  scope: { kind: "workspace" },
  filters: {},
  sort: { field: "position", direction: "asc" },
};

const VISIBLE_STATUSES: IssueStatus[] = ["backlog", "todo", "in_progress"];

function UngroupedListHarness({
  visibleStatuses = VISIBLE_STATUSES,
  childProgressMap = new Map<string, { total: number; done: number }>(),
}: {
  visibleStatuses?: IssueStatus[];
  childProgressMap?: Map<string, { total: number; done: number }>;
}) {
  const branch = useIssueNoneBranch({
    wsId: WS_ID,
    query: QUERY,
    includeHierarchy: true,
    enabled: true,
  });
  return (
    <ListView
      issues={branch.issues}
      visibleStatuses={visibleStatuses}
      childProgressMap={childProgressMap}
      nonePage={branch.page}
    />
  );
}

describe("FlatIssueSection inline hierarchy hydration", () => {
  let qc: QueryClient;
  let api: ApiClient;
  let viewStore: ReturnType<typeof getIssueSurfaceViewStore>;
  let listIssueTableRows: ReturnType<typeof vi.fn<ApiClient["listIssueTableRows"]>>;
  let getIssue: ReturnType<typeof vi.fn<ApiClient["getIssue"]>>;

  const gp = makeIssue("gp-1", "Grandparent 1", { position: 20 });
  const parent = makeIssue("p-1", "Parent 1", { parent_issue_id: gp.id, position: 19 });
  const child1 = makeIssue("c-1", "Child 1 On Page 1", { parent_issue_id: parent.id, position: 1 });
  const siblingUnloaded = makeIssue("c-2", "Sibling Unloaded", { parent_issue_id: parent.id, position: 21 });

  const hiddenStatusParent = makeIssue("p-hidden", "Hidden Done Parent", { status: "done", position: 18 });
  const childOfHiddenParent = makeIssue("c-hidden", "Child Of Done Parent", {
    parent_issue_id: hiddenStatusParent.id,
    position: 2,
  });

  const page1Parent = makeIssue("p-page1", "Parent On Page 1", { position: 3 });
  const page1ParentChild = makeIssue("c-page1-sub", "Unloaded Child Of Page 1 Parent", {
    parent_issue_id: page1Parent.id,
    position: 22,
  });

  const page2Issue = makeIssue("page2-1", "Page 2 Standalone", { position: 4 });

  beforeEach(() => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false, gcTime: 0 } } });
    qc.setQueryData(workspaceKeys.list(), [{ id: WS_ID, slug: "synthetic", name: "Synthetic" }]);
    api = new ApiClient("http://unused.invalid");
    vi.spyOn(api, "listWorkspaces").mockResolvedValue([
      { id: WS_ID, slug: "synthetic", name: "Synthetic" },
    ] as never);
    vi.spyOn(api, "listIssueStatuses").mockResolvedValue({
      statuses: [],
      categories: ["unstarted", "started", "done", "closed"],
      total: 0,
    });
    vi.spyOn(api, "listMembers").mockResolvedValue([]);
    vi.spyOn(api, "listAgents").mockResolvedValue([]);
    vi.spyOn(api, "listSquads").mockResolvedValue([]);
    vi.spyOn(api, "listProjects").mockResolvedValue({ projects: [], total: 0 });
    vi.spyOn(api, "listLabels").mockResolvedValue({ labels: [], total: 0 });
    vi.spyOn(api, "listProperties").mockResolvedValue({ properties: [], total: 0 });
    vi.spyOn(api, "listIssueWakeupSummaries").mockResolvedValue([]);
    vi.spyOn(api, "listPausedWakeups").mockResolvedValue([]);

    getIssue = vi.fn(async () => {
      throw new Error("GET /api/issues/:id must not be called when related_rows is provided");
    });
    vi.spyOn(api, "getIssue").mockImplementation(getIssue);

    listIssueTableRows = vi.fn(async (request: IssueTableRowsRequest): Promise<IssueTableRowsResponse> => {
      if (request.page?.cursor === "cursor-2") {
        return {
          query_fingerprint: "fp-1",
          group_key: null,
          parent_id: null,
          total: 4,
          branch_total: 1,
          next_cursor: null,
          rows: [{ issue: page2Issue, direct_child_count: 0 }],
          related_rows: [],
        };
      }
      return {
        query_fingerprint: "fp-1",
        group_key: null,
        parent_id: null,
        total: 4,
        branch_total: 3,
        next_cursor: "cursor-2",
        rows: [
          { issue: child1, direct_child_count: 0 },
          { issue: childOfHiddenParent, direct_child_count: 0 },
          { issue: page1Parent, direct_child_count: 0 },
        ],
        related_rows: [
          { issue: parent, direct_child_count: 0 },
          { issue: hiddenStatusParent, direct_child_count: 0 },
          { issue: gp, direct_child_count: 0 },
          { issue: siblingUnloaded, direct_child_count: 0 },
          { issue: page1ParentChild, direct_child_count: 0 },
        ],
      };
    });
    vi.spyOn(api, "listIssueTableRows").mockImplementation(listIssueTableRows);

    setApiInstance(api);
    registerAuthStore(
      createAuthStore({
        api,
        storage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      }),
    );

    pruneIssueSurfaceViewStates([]);
    viewStore = getIssueSurfaceViewStore("inline-hierarchy-test");
    viewStore.setState({
      viewMode: "list",
      grouping: "none",
      listRelatedTasks: true,
      listCollapsedParents: [],
    });
  });

  afterEach(() => {
    cleanup();
    qc.clear();
    pruneIssueSurfaceViewStates([]);
    vi.restoreAllMocks();
  });

  function mount(childProgressMap?: Map<string, { total: number; done: number }>) {
    return render(
      <QueryClientProvider client={qc}>
        <WorkspaceSlugProvider slug="synthetic">
          <I18nProvider locale="en" resources={getTestResources("en")}>
            <NavigationProvider
              value={{
                pathname: "/synthetic/issues",
                searchParams: new URLSearchParams(),
                hash: "",
                push: () => {},
                replace: () => {},
                back: () => {},
                getShareableUrl: (path) => path,
              }}
            >
              <ViewStoreProvider store={viewStore}>
                <IssueContextMenuProvider>
                  <UngroupedListHarness childProgressMap={childProgressMap} />
                </IssueContextMenuProvider>
              </ViewStoreProvider>
            </NavigationProvider>
          </I18nProvider>
        </WorkspaceSlugProvider>
      </QueryClientProvider>,
    );
  }

  it("issues 1 table/rows request per page, 0 getIssue requests, and matches legacy buildListTreeRows output", async () => {
    const childProgress = new Map([
      [parent.id, { total: 2, done: 0 }],
      [page1Parent.id, { total: 1, done: 0 }],
    ]);
    mount(childProgress);

    await waitFor(() => {
      expect(screen.getAllByTestId("tree-row")).toHaveLength(7);
    });

    // Exactly 1 POST /api/issues/table/rows with include_hierarchy: true, and 0 GET /api/issues/:id.
    expect(listIssueTableRows).toHaveBeenCalledTimes(1);
    expect(listIssueTableRows).toHaveBeenCalledWith(
      expect.objectContaining({
        group: { kind: "none" },
        hierarchy: { enabled: false },
        parent_id: null,
        include_hierarchy: true,
      }),
    );
    expect(getIssue).not.toHaveBeenCalled();

    // Compute the exact output the legacy 3-tier hook (withParents x2 + withChildren + buildListTreeRows) produces.
    const page1Rows = [child1, childOfHiddenParent, page1Parent];
    const legacyFamily = withParents(
      page1Rows,
      [parent, hiddenStatusParent].filter((p) => VISIBLE_STATUSES.includes(p.status)),
    );
    const legacyWithGp = withParents(
      legacyFamily,
      [gp].filter((p) => VISIBLE_STATUSES.includes(p.status)),
    );
    const legacyMerged = withChildren(legacyWithGp, [siblingUnloaded, page1ParentChild]);
    const expectedTree = buildListTreeRows(legacyMerged, new Set());

    const rendered = screen.getAllByTestId("tree-row").map((el) => ({
      id: el.getAttribute("data-issue-id"),
      depth: Number(el.getAttribute("data-depth")),
    }));
    expect(rendered).toEqual(
      expectedTree.map((row) => ({ id: row.issue.id, depth: row.depth })),
    );
    // Hidden-status parent ("done") must not appear in the tree.
    expect(rendered.some((r) => r.id === hiddenStatusParent.id)).toBe(false);

    // Clicking Load more sends exactly 1 cursor request with include_hierarchy: true and 0 getIssue requests.
    const loadMoreBtn = screen.getByRole("button", { name: /load more/i });
    fireEvent.click(loadMoreBtn);

    await waitFor(() => {
      expect(screen.getAllByTestId("tree-row")).toHaveLength(8);
    });
    expect(listIssueTableRows).toHaveBeenCalledTimes(2);
    expect(listIssueTableRows).toHaveBeenNthCalledWith(
      2,
      expect.objectContaining({
        include_hierarchy: true,
        page: { limit: 50, cursor: "cursor-2" },
      }),
    );
    expect(getIssue).not.toHaveBeenCalled();
  });
});
