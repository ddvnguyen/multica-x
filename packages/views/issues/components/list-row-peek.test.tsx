import { useIssueOpeningStore } from "@multica/core/issues/stores/issue-opening-store";
import { useIssueSelectionStore } from "@multica/core/issues/stores/selection-store";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Issue } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { IssueOpeningCapabilityProvider } from "../surface/issue-opening-capability";
import {
  IssuePeekActionsContext,
  IssuePeekIdContext,
  type IssuePeekActions,
} from "../surface/peek-context";
import { ListRow, rowParity, type RowParity } from "./list-row";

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
  useCurrentWorkspace: () => ({ id: "ws-1", slug: "acme" }),
}));

vi.mock("@multica/core/issues/stores/view-store-context", () => ({
  useViewStore: (selector: (state: unknown) => unknown) =>
    selector({ cardProperties: { labels: true }, cardPropertyIds: [] }),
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

const issue = {
  id: "issue-1",
  identifier: "MUL-1",
  title: "Peekable row",
  status: "todo",
  priority: "none",
  labels: [{ id: "bug", name: "Bug", color: "#cc0000" }],
  properties: {},
} as unknown as Issue;

function renderRow(peekedId: string | null = null, parity: RowParity = "even", rowIssue: Issue = issue) {
  return render(
    <NavigationProvider value={navigation}>
      <IssueOpeningCapabilityProvider>
          <IssuePeekActionsContext.Provider value={peek}>
            <IssuePeekIdContext.Provider value={peekedId}>
              <ListRow issue={rowIssue} parity={parity} />
            </IssuePeekIdContext.Provider>
          </IssuePeekActionsContext.Provider>
        </IssueOpeningCapabilityProvider>
    </NavigationProvider>,
  );
}

describe("ListRow side peek", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useIssueOpeningStore.setState({ openMode: "page" });
    useIssueSelectionStore.getState().clear();
  });

  it("opens the peek on Shift+Click and still navigates on a plain click", () => {
    renderRow();
    expect(fireEvent.click(screen.getByRole("link"), { shiftKey: true })).toBe(false);
    expect(peek.toggle).toHaveBeenCalledWith("issue-1");
    expect(navigation.push).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("link"));
    expect(navigation.push).toHaveBeenCalledWith("/acme/issues/MUL-1");
  });

  it("opens the issue from a label and previews it on Shift+click", () => {
    renderRow();
    const label = screen.getByText("Bug");
    fireEvent.click(label);
    expect(navigation.push).toHaveBeenCalledWith("/acme/issues/MUL-1");
    fireEvent.click(label, { shiftKey: true });
    expect(peek.toggle).toHaveBeenCalledWith("issue-1");
    expect(navigation.push).toHaveBeenCalledTimes(1);
  });

  it("opens on a plain click when side preview is preferred", () => {
    useIssueOpeningStore.getState().setOpenMode("peek");
    renderRow();
    fireEvent.click(screen.getByRole("link"));
    expect(peek.open).toHaveBeenCalledWith("issue-1");
    expect(navigation.push).not.toHaveBeenCalled();
  });

  it("marks the peeked row with a clean highlight and no colored left border bar", () => {
    const { container } = renderRow("issue-1");
    const row = container.querySelector('[data-peek-target="issue-1"]');
    expect(row).toHaveAttribute("data-peeked");
    expect(row?.className).toContain("data-[peeked]:bg-");
    expect(row?.className).not.toContain("inset_2px_0_0");
  });
});

describe("ListRow theme hooks", () => {
  beforeEach(() => {
    useIssueSelectionStore.getState().clear();
  });

  it("alternates parity by index within the group", () => {
    expect([0, 1, 2, 3].map(rowParity)).toEqual(["even", "odd", "even", "odd"]);
  });

  it("exposes parity and follows the selection", () => {
    const { container } = renderRow(null, "odd");
    const row = container.querySelector('[data-mc="issue-row"]');
    expect(row).toHaveAttribute("data-parity", "odd");
    expect(row).toHaveAttribute("data-selected", "false");

    fireEvent.click(screen.getByRole("checkbox"));
    expect(row).toHaveAttribute("data-selected", "true");
  });

  it("renders design-system Checkbox and tabular-nums identifier", () => {
    renderRow();
    const checkbox = screen.getByRole("checkbox");
    expect(checkbox).toHaveAttribute("data-slot", "checkbox");
    expect(checkbox.tagName).not.toBe("INPUT");
    expect(screen.getByText("MUL-1")).toHaveClass("tabular-nums");
  });
});

// M-907: the list row carries the latest run's tier stamp beside the agent
// activity mark, and nothing extra for plain-Agent runs.
describe("ListRow latest run tier stamp", () => {
  beforeEach(() => {
    useIssueSelectionStore.getState().clear();
  });

  function renderStampedRow(latestRun: Issue["latest_run"]) {
    return renderRow(null, "even", { ...issue, latest_run: latestRun });
  }

  it("renders the tier badge for a Role-triggered run", () => {
    const { container } = renderStampedRow({
      tier_id: "tier-a",
      tier_name: "fast",
      tier_explicit: true,
      model_override: "model-a",
      runtime_id: "rt-a",
    });
    expect(container.querySelector('[data-mc="latest-run-tier-badge"]')).not.toBeNull();
  });

  it("renders the badge for a failover replacement run", () => {
    const { container } = renderStampedRow({
      tier_id: "tier-a",
      tier_name: "fast",
      failover_from: { tier_name: "old", reason: "provider_quota_limit" },
    });
    expect(container.querySelector('[data-mc="latest-run-tier-badge"]')).not.toBeNull();
  });

  it("renders nothing extra for a plain-Agent run", () => {
    const { container } = renderStampedRow({ model_override: "model-a", runtime_id: "rt-a" });
    expect(container.querySelector('[data-mc="latest-run-tier-badge"]')).toBeNull();
  });

  it("renders nothing extra without a stamp", () => {
    const { container } = renderStampedRow(undefined);
    expect(container.querySelector('[data-mc="latest-run-tier-badge"]')).toBeNull();
  });
});
