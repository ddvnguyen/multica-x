import { useIssueSelectionStore } from "@multica/core/issues/stores/selection-store";
import { render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Issue } from "@multica/core/types";
import { NavigationProvider, type NavigationAdapter } from "../../navigation";
import { ListRow } from "./list-row";

const viewState = vi.hoisted(() => ({ listShowSelectBox: true as boolean | undefined }));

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
    selector({
      cardProperties: {},
      cardPropertyIds: [],
      listShowSelectBox: viewState.listShowSelectBox,
    }),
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

const issue = {
  id: "issue-1",
  identifier: "MUL-1",
  title: "Selectable row",
  status: "todo",
  priority: "none",
  labels: [],
  properties: {},
} as unknown as Issue;

function renderRow() {
  return render(
    <NavigationProvider value={navigation}>
      <ListRow issue={issue} parity="even" />
    </NavigationProvider>,
  );
}

describe("ListRow select box toggle (M-1000)", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    useIssueSelectionStore.getState().clear();
    viewState.listShowSelectBox = true;
  });

  it("renders the select checkbox when the toggle is on", () => {
    renderRow();
    expect(screen.getByRole("checkbox")).toBeInTheDocument();
    expect(screen.getByRole("link")).toHaveTextContent("Selectable row");
  });

  it("renders the select checkbox by default when the toggle is unset", () => {
    viewState.listShowSelectBox = undefined;
    renderRow();
    expect(screen.getByRole("checkbox")).toBeInTheDocument();
  });

  it("hides the select checkbox but keeps the row link when toggled off", () => {
    viewState.listShowSelectBox = false;
    renderRow();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(screen.getByRole("link")).toHaveTextContent("Selectable row");
  });
});
