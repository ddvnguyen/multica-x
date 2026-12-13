// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { DndContext } from "@dnd-kit/core";
import { SortableContext } from "@dnd-kit/sortable";
import type { Issue } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { IssueOpeningCapabilityProvider } from "../surface/issue-opening-capability";
import { DraggableBoardCard } from "./board-card";

vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useQuery: () => ({ data: [] }),
}));

vi.mock("@multica/core/hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));

vi.mock("@multica/core/properties", () => ({
  propertyListOptions: () => ({ queryKey: ["properties"] }),
}));

vi.mock("@multica/core/paths", () => ({
  issueRouteRef: (issue: { id: string; identifier?: string | null }) => issue.identifier || issue.id,
  useWorkspacePaths: () => ({ issueDetail: (id: string) => `/acme/issues/${id}` }),
}));

vi.mock("@multica/core/issues/stores/view-store-context", () => ({
  useViewStore: (selector: (state: unknown) => unknown) =>
    selector({
      viewMode: "board",
      grouping: "status",
      swimlaneGrouping: "assignee",
      cardProperties: {},
      cardPropertyIds: [],
    }),
}));

vi.mock("@multica/core/workspace/hooks", () => ({
  useActorName: () => ({ getActorName: () => "Someone" }),
}));

vi.mock("../../i18n", () => ({
  useLocale: () => "en",
  useT: () => ({ t: () => "Translated" }),
  useTimeAgo: () => () => "now",
}));

vi.mock("../actions", () => ({
  IssueActionsContextMenu: ({ children }: { children: ReactNode }) => children,
}));

vi.mock("./issue-agent-activity-indicator", () => ({
  IssueAgentActivityIndicator: () => null,
}));

vi.mock("./custom-status-chip", () => ({
  CustomStatusChip: () => null,
  useIsCustomStatus: () => false,
}));

const navigation: NavigationAdapter = {
  push: vi.fn(),
  replace: vi.fn(),
  back: vi.fn(),
  pathname: "/acme/issues",
  searchParams: new URLSearchParams(),
  hash: "",
  getShareableUrl: (path) => `https://app.example${path}`,
};

function baseIssue(overrides: Partial<Issue> = {}): Issue {
  return {
    id: "issue-1",
    identifier: "MUL-1",
    title: "Card",
    description: null,
    status: "todo",
    priority: "none",
    assignee_type: null,
    assignee_id: null,
    parent_issue_id: null,
    labels: [],
    properties: {},
    start_date: null,
    due_date: null,
    updated_at: "2026-09-27T00:00:00Z",
    ...overrides,
  } as unknown as Issue;
}

function renderCard(issue: Issue) {
  return render(
    <NavigationProvider value={navigation}>
      <IssueOpeningCapabilityProvider>
        <DndContext>
          <SortableContext items={[issue.id]}>
            <DraggableBoardCard issue={issue} />
          </SortableContext>
        </DndContext>
      </IssueOpeningCapabilityProvider>
    </NavigationProvider>,
  );
}

afterEach(cleanup);

describe("BoardCardContent parent pill (M-903)", () => {
  it("marks a child card with the parent pill", () => {
    renderCard(baseIssue({ parent_issue_id: "parent-9" }));
    expect(screen.getByText("↳")).toBeTruthy();
  });

  it("shows no parent pill on a top-level card", () => {
    const { container } = renderCard(baseIssue());
    expect(container.textContent).not.toContain("↳");
  });
});
