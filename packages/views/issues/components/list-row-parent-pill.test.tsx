// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Issue } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { IssueOpeningCapabilityProvider } from "../surface/issue-opening-capability";
import {
  IssuePeekActionsContext,
  IssuePeekIdContext,
  type IssuePeekActions,
} from "../surface/peek-context";
import { ListRow } from "./list-row";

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
    selector({ cardProperties: {}, cardPropertyIds: [] }),
}));

vi.mock("../../i18n", () => ({
  useLocale: () => "en",
  useT: () => ({ t: () => "Translated" }),
}));

vi.mock("../actions", () => ({
  IssueActionsContextMenu: ({ children }: { children: ReactNode }) => children,
}));

vi.mock("./issue-agent-activity-indicator", () => ({
  IssueAgentActivityIndicator: () => null,
}));

vi.mock("./custom-status-chip", () => ({
  CustomStatusChip: () => null,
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

const peek: IssuePeekActions = {
  open: vi.fn(),
  toggle: vi.fn(),
  close: vi.fn(),
  publishColumns: vi.fn(),
};

function baseIssue(overrides: Partial<Issue> = {}): Issue {
  return {
    id: "issue-1",
    identifier: "MUL-1",
    title: "Row",
    status: "todo",
    priority: "none",
    parent_issue_id: null,
    labels: [],
    properties: {},
    ...overrides,
  } as unknown as Issue;
}

function renderRow(issue: Issue) {
  return render(
    <NavigationProvider value={navigation}>
      <IssueOpeningCapabilityProvider>
        <IssuePeekActionsContext.Provider value={peek}>
          <IssuePeekIdContext.Provider value={null}>
            <ListRow issue={issue} parity="even" />
          </IssuePeekIdContext.Provider>
        </IssuePeekActionsContext.Provider>
      </IssueOpeningCapabilityProvider>
    </NavigationProvider>,
  );
}

afterEach(cleanup);

describe("ListRow parent pill (M-903)", () => {
  it("marks a child row with the parent pill", () => {
    renderRow(baseIssue({ parent_issue_id: "parent-9" }));
    expect(screen.getByText("↳")).toBeTruthy();
  });

  it("shows no parent pill on a top-level row", () => {
    const { container } = renderRow(baseIssue());
    expect(container.textContent).not.toContain("↳");
  });
});
