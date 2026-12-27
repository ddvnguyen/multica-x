import { screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { NavigationProvider, type NavigationAdapter } from "../navigation";
import { renderWithI18n } from "../test/i18n";
import { AppBottomBar } from "./bottom-bar";

const h = vi.hoisted(() => ({
  chat: { floatingChatEnabled: true },
  isMobile: false,
  isTouchWeb: false,
  isDesktopApp: false,
  workspace: { id: "ws-test" } as { id: string } | null,
  // The shell's chat placement: the web SPA puts the sessions in the header
  // strip and drops the footer's chat (M-413).
  chatTabsInHeader: false,
  trialVisible: false,
  offlineRuns: null as { count: number; label: string; href: string } | null,
}));

vi.mock("@multica/core/permissions", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@multica/core/permissions")>()),
  useIsGuest: () => false,
}));
vi.mock("@multica/core/chat", () => ({
  useChatStore: Object.assign(
    (selector: (state: typeof h.chat) => unknown) => selector(h.chat),
    { getState: () => h.chat },
  ),
}));
vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => h.workspace,
  useWorkspacePaths: () => ({ chat: () => "/acme/chat" }),
}));
vi.mock("@multica/ui/hooks/use-mobile", () => ({
  useIsMobile: () => h.isMobile,
  useIsTouchWeb: () => h.isTouchWeb,
  isDesktopApp: () => h.isDesktopApp,
}));
vi.mock("./panels/team-status", () => ({ useOwnOfflineRunsAlert: () => h.offlineRuns }));
vi.mock("../chat/components/chat-bar", () => ({ ChatBar: () => <div data-testid="chat-bar" /> }));
vi.mock("../tabs/chat-tabs", () => ({ useChatTabsInHeader: () => h.chatTabsInHeader }));
vi.mock("../billing/trial-status", () => ({
  TrialStatus: () => (h.trialVisible ? <a href="/acme/settings">Trial</a> : null),
  useTrialStatusVisible: () => h.trialVisible,
}));
vi.mock("./realtime-status", () => ({ RealtimeConnectionStatus: () => null }));

function renderBar(pathname = "/acme/issues") {
  const adapter: NavigationAdapter = {
    push: vi.fn(),
    replace: vi.fn(),
    back: vi.fn(),
    pathname,
    searchParams: new URLSearchParams(),
    hash: "",
    getShareableUrl: (path) => path,
  };
  return renderWithI18n(
    <NavigationProvider value={adapter}>
      <AppBottomBar />
    </NavigationProvider>,
  );
}

beforeEach(() => {
  h.chat.floatingChatEnabled = true;
  h.isMobile = false;
  h.isTouchWeb = false;
  h.isDesktopApp = false;
  h.workspace = { id: "ws-test" };
  h.chatTabsInHeader = false;
  h.trialVisible = false;
  h.offlineRuns = null;
});

describe("AppBottomBar", () => {
  it("shows only quick chat when no runs wait on an offline machine", () => {
    renderBar();

    expect(screen.getByRole("contentinfo", { name: "Status bar" })).toBeInTheDocument();
    expect(screen.getByTestId("chat-bar")).toBeInTheDocument();
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("shows the offline machine alert and links to it", () => {
    h.offlineRuns = { count: 3, label: "Studio offline · 3 runs waiting", href: "/acme/runtimes/m1" };
    renderBar();

    expect(
      screen.getByRole("link", { name: "Studio offline · 3 runs waiting" }),
    ).toHaveAttribute("href", "/acme/runtimes/m1");
  });

  it("drops quick chat on the Chat tab, which already shows it full-page", () => {
    renderBar("/acme/chat");
    expect(screen.queryByTestId("chat-bar")).not.toBeInTheDocument();
  });

  it("renders no footer at all when the header hosts the chat and nothing is stuck", () => {
    h.chatTabsInHeader = true;
    expect(renderBar().container).toBeEmptyDOMElement();
  });

  it("keeps the status row when the header hosts the chat, without a second chat bar", () => {
    h.chatTabsInHeader = true;
    h.offlineRuns = {
      count: 1,
      label: "1 run waiting on an offline runtime",
      href: "/acme/runtimes/m1",
    };
    renderBar();

    expect(screen.queryByTestId("chat-bar")).not.toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: "1 run waiting on an offline runtime" }),
    ).toBeInTheDocument();
  });

  it("keeps a trial notice as the bar's only content", () => {
    h.chatTabsInHeader = true;
    h.trialVisible = true;
    renderBar();

    expect(screen.getByRole("link", { name: "Trial" })).toBeInTheDocument();
    expect(screen.queryByTestId("chat-bar")).not.toBeInTheDocument();
  });

  it("renders nothing when the chat preference is off and no status shows", () => {
    h.chat.floatingChatEnabled = false;
    expect(renderBar().container).toBeEmptyDOMElement();
  });

  it("renders nothing on a narrow window, on touch-primary web devices, or without a workspace", () => {
    h.isMobile = true;
    expect(renderBar().container).toBeEmptyDOMElement();

    h.isMobile = false;
    h.isTouchWeb = true;
    expect(renderBar().container).toBeEmptyDOMElement();

    h.isTouchWeb = false;
    h.workspace = null;
    expect(renderBar().container).toBeEmptyDOMElement();
  });

  it("carries the CSS coarse-pointer hide rule on Web so SSR first paint never flashes on touch screens", () => {
    renderBar();

    expect(screen.getByRole("contentinfo", { name: "Status bar" })).toHaveClass(
      "hidden",
      "md:flex",
      "pointer-coarse:hidden",
    );
  });

  it("keeps the bottom bar visible without pointer-coarse:hidden in the Electron Desktop app", () => {
    h.isDesktopApp = true;
    h.isTouchWeb = false;
    renderBar();

    const footer = screen.getByRole("contentinfo", { name: "Status bar" });
    expect(footer).toHaveClass("hidden", "md:flex");
    expect(footer).not.toHaveClass("pointer-coarse:hidden");
    expect(screen.getByTestId("chat-bar")).toBeInTheDocument();
  });
});
