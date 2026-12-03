import { afterAll, describe, expect, it, vi, beforeEach } from "vitest";
import type { ReactElement } from "react";
import {
  render as renderRtl,
  renderHook,
  fireEvent,
  waitFor,
  within,
  type RenderResult,
} from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { I18nProvider } from "@multica/core/i18n/react";
import type { SupportedLocale } from "@multica/core/i18n";
import { RESOURCES } from "@multica/views/locales";
import { useScrollFade } from "@multica/ui/hooks/use-scroll-fade";

type MockTab = {
  id: string;
  url: string;
  title: string;
  pinned: boolean;
};

const state = vi.hoisted(() => ({
  activeWorkspaceSlug: "acme" as string | null,
  byWorkspace: {
    acme: {
      activeTabId: "tA",
      tabs: [
        { id: "tA", url: "/acme/issues", title: "Issues", pinned: false },
        { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
      ] as MockTab[],
    },
  } as Record<string, { activeTabId: string; tabs: MockTab[] }>,
  togglePin: vi.fn<(tabId: string) => void>(),
  closeTab: vi.fn<(tabId: string) => void>(),
  closeOtherTabs: vi.fn<(tabId: string) => void>(),
  closeTabsToRight: vi.fn<(tabId: string) => void>(),
  setActiveTab: vi.fn<(tabId: string) => void>(),
  moveTab: vi.fn<(from: number, to: number) => void>(),
  addTab: vi.fn<(path: string, title: string) => string>(),
  updateTab: vi.fn<(tabId: string, patch: { title?: string }) => void>(),
  openIssueWindow: vi.fn(),
  prefetch: vi.fn<(path: string) => void>(),
}));

// The chat tab's identity rule is part of the strip's contract (one session,
// one tab), so the test uses the real helper instead of restating it.
vi.mock("@multica/core/tabs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/tabs")>();
  const store = {
    get activeWorkspaceSlug() {
      return state.activeWorkspaceSlug;
    },
    get byWorkspace() {
      return state.byWorkspace;
    },
    togglePin: state.togglePin,
    closeTab: state.closeTab,
    closeOtherTabs: state.closeOtherTabs,
    closeTabsToRight: state.closeTabsToRight,
    setActiveTab: state.setActiveTab,
    moveTab: state.moveTab,
    addTab: state.addTab,
    openTab: state.addTab,
    updateTab: state.updateTab,
  };
  const useTabStore = Object.assign(
    (selector?: (s: typeof store) => unknown) =>
      selector ? selector(store) : store,
    { getState: () => store },
  );
  const useActiveGroup = () =>
    state.activeWorkspaceSlug
      ? (state.byWorkspace[state.activeWorkspaceSlug] ?? null)
      : null;
  return { ...actual, useTabStore, useActiveGroup };
});

// Chat tab decoration reads the same caches the Chat surfaces use; the strip
// tests seed them below so the status is visible on the first render.
const chatData = vi.hoisted(() => ({
  sessions: [] as { id: string; has_unread?: boolean }[],
  tasks: [] as { chat_session_id: string }[],
}));
vi.mock("@multica/core/chat/queries", () => ({
  chatSessionsOptions: () => ({
    queryKey: ["tab-bar-test", "chat-sessions"],
    queryFn: async () => chatData.sessions,
    staleTime: Infinity,
  }),
  pendingChatTasksOptions: () => ({
    queryKey: ["tab-bar-test", "chat-tasks"],
    queryFn: async () => ({ tasks: chatData.tasks }),
    staleTime: Infinity,
  }),
}));

vi.mock("@multica/views/navigation", () => ({
  useNavigation: () => ({
    getShareableUrl: (path: string) => `https://app.example${path}`,
    prefetch: state.prefetch,
  }),
}));

vi.mock("@multica/core/paths", async (importOriginal) => ({
  // Spread the real module so pure helpers (parseTabSubject etc.) keep working.
  ...(await importOriginal<typeof import("@multica/core/paths")>()),
  paths: {
    workspace: (slug: string) => ({
      issues: () => `/${slug}/issues`,
    }),
  },
  // Chat tab decoration resolves the workspace id from the current workspace;
  // the strip renders outside a workspace route provider in these tests.
  useCurrentWorkspace: () => ({ id: "ws-1", slug: "acme" }),
}));

// The tab bar's presentation (URL/cache → visual + title) is covered by the
// views tab-presentation tests. Here we stub it so the strip-behavior tests
// (overflow, pin, close, context menu) don't need the whole query stack. By
// default `title` mirrors the persisted tab title (matching the real hook's
// fallback); a test can set `pres.title` to simulate a resolved title that
// differs, to exercise resolved-title persistence.
const pres = vi.hoisted(() => ({ title: null as string | null, titleResolved: true }));
vi.mock("@multica/views/layout", () => ({
  useTabPresentation: vi.fn((_url: string, fallbackTitle?: string) => ({
    visual: { kind: "icon", icon: "ListTodo" },
    title: pres.title ?? fallbackTitle ?? "",
    titleResolved: pres.titleResolved,
  })),
  ResourceLeadingVisual: ({ visual }: { visual: { kind: string; icon?: string } }) => (
    <span data-testid="tab-leading" data-visual-kind={visual.kind} data-icon={visual.icon} />
  ),
}));

import { TabBar } from "./tab-bar";

const testHost = {
  parseIssueWindowPath: (url: string) => {
    const match = /^\/([^/]+)\/issues\/([^/?#]+)([?#].*)?$/.exec(url);
    const slug = match?.[1];
    const issueId = match?.[2];
    if (!match || slug === undefined || issueId === undefined) return null;
    return { path: url, workspaceSlug: slug, issueId };
  },
  openIssueWindow: (...args: unknown[]) => {
    (state.openIssueWindow as (...a: unknown[]) => void)(...args);
  },
};

function renderTabBar(host?: typeof testHost) {
  return render(host ? <TabBar host={host} /> : <TabBar />);
}

/** Replace the acme group's tabs (the group is seeded in `reset`). */
function setAcmeTabs(
  tabs: { id: string; url: string; title: string; pinned: boolean }[],
): void {
  const group = state.byWorkspace.acme;
  expect(group).toBeDefined();
  if (!group) throw new Error("expected acme group");
  group.tabs = tabs;
}

/** Set the acme group's active tab (the group is seeded in `reset`). */
function setAcmeActiveTabId(id: string): void {
  const group = state.byWorkspace.acme;
  expect(group).toBeDefined();
  if (!group) throw new Error("expected acme group");
  group.activeTabId = id;
}

function acmeTabs(): { id: string; url: string; title: string; pinned: boolean }[] {
  const tabs = state.byWorkspace.acme?.tabs;
  expect(tabs).toBeDefined();
  if (!tabs) throw new Error("expected acme tabs");
  return tabs;
}

import { useTabPresentation } from "@multica/views/layout";

/**
 * The strip's providers: i18n, plus the query client the chat tab decoration
 * reads the chat caches from.
 */
function withProviders(
  ui: ReactElement,
  locale: SupportedLocale = "en",
): ReactElement {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  qc.setQueryData(["tab-bar-test", "chat-sessions"], chatData.sessions);
  qc.setQueryData(["tab-bar-test", "chat-tasks"], { tasks: chatData.tasks });
  return (
    <QueryClientProvider client={qc}>
      <I18nProvider locale={locale} resources={RESOURCES}>
        {ui}
      </I18nProvider>
    </QueryClientProvider>
  );
}

function render(
  ui: ReactElement,
  locale: SupportedLocale = "en",
): RenderResult {
  return renderRtl(withProviders(ui, locale));
}

function englishTabBar(): ReactElement {
  return withProviders(<TabBar />);
}

function reset() {
  state.activeWorkspaceSlug = "acme";
  state.byWorkspace = {
    acme: {
      activeTabId: "tA",
      tabs: [
        { id: "tA", url: "/acme/issues", title: "Issues", pinned: false },
        { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
      ],
    },
  };
  state.togglePin.mockReset();
  state.closeTab.mockReset();
  state.closeOtherTabs.mockReset();
  state.closeTabsToRight.mockReset();
  state.setActiveTab.mockReset();
  state.moveTab.mockReset();
  state.addTab.mockReset();
  state.updateTab.mockReset();
  state.openIssueWindow.mockReset();
  state.prefetch.mockReset();
  pres.title = null;
  pres.titleResolved = true;
  chatData.sessions = [];
  chatData.tasks = [];
  vi.mocked(useTabPresentation).mockClear();
}

beforeEach(() => {
  reset();
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    addListener: vi.fn(),
    removeListener: vi.fn(),
    dispatchEvent: vi.fn(),
  }));
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("desktopAPI", {
    openIssueWindow: state.openIssueWindow,
  });
});

afterAll(() => vi.unstubAllGlobals());

describe("TabBar hover action buttons", () => {
  it("renders a Pin button on every unpinned tab and an Unpin button on every pinned tab", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
    ]);
    const { getAllByLabelText } = render(<TabBar />);
    expect(getAllByLabelText("Unpin tab")).toHaveLength(1);
    expect(getAllByLabelText("Pin tab")).toHaveLength(1);
  });

  it("clicking the Pin button calls togglePin for the tab", () => {
    const { getAllByLabelText } = render(<TabBar />);
    const pinButtons = getAllByLabelText("Pin tab");
    const pinB = pinButtons[1];
    expect(pinB).toBeDefined();
    if (!pinB) throw new Error("expected pin button");
    fireEvent.click(pinB); // click Pin on tB (Projects)
    expect(state.togglePin).toHaveBeenCalledWith("tB");
  });

  it("clicking the Unpin button on a pinned tab calls togglePin", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
    ]);
    const { getByLabelText } = render(<TabBar />);
    fireEvent.click(getByLabelText("Unpin tab"));
    expect(state.togglePin).toHaveBeenCalledWith("tA");
  });

  it("hides the X close button on a pinned tab but keeps it on an unpinned tab", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
    ]);
    const { queryAllByLabelText } = render(<TabBar />);
    // Only the unpinned tab exposes a Close affordance — pinned tab requires
    // explicit Unpin first (RFC §3 D3c FINAL).
    expect(queryAllByLabelText("Close tab")).toHaveLength(1);
  });

  it("keeps the full title visible on a pinned tab (no icon-only collapse)", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
    ]);
    const { getByLabelText } = render(<TabBar />);
    const pinnedTab = getByLabelText("Issues (pinned)");
    expect(within(pinnedTab).getByText("Issues")).toBeTruthy();
  });

  // MUL-4370: each tab renders the shared ResourceLeadingVisual keyed off its
  // URL. (Which visual/title a URL resolves to is covered by the views
  // tab-presentation tests; here we only assert the strip wires it in.)
  it("renders the resource leading visual for every tab", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/autopilots", title: "Autopilots", pinned: false },
      { id: "tB", url: "/acme/projects/proj-1", title: "Project", pinned: false },
    ]);
    const { getByLabelText } = render(<TabBar />);
    expect(
      getByLabelText("Autopilots").querySelector('[data-testid="tab-leading"]'),
    ).toBeTruthy();
    expect(
      getByLabelText("Project").querySelector('[data-testid="tab-leading"]'),
    ).toBeTruthy();
  });

  // Pin is a secondary state, not an identity: a pinned tab keeps its resource
  // leading visual rather than collapsing to a Pin glyph (PRD).
  it("keeps the resource leading visual on a pinned tab (pin does not replace it)", () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
    ]);
    const { getByLabelText } = render(<TabBar />);
    const pinnedTab = getByLabelText("Issues (pinned)");
    // The leading slot is the resource visual (size-3.5), not a Pin glyph. The
    // only Pin lives in the size-2.5 hover action button.
    expect(pinnedTab.querySelector('[data-testid="tab-leading"]')).toBeTruthy();
    expect(pinnedTab.querySelector(".icon-pin.size-3\\.5")).toBeNull();
  });
});

describe("TabBar title persistence", () => {
  it("loads tab identities and persists resolved titles for background tabs too", () => {
    pres.title = "MUL-1: Fixed";
    setAcmeTabs([
      { id: "tA", url: "/acme/issues/i1", title: "Issues", pinned: false },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
    ]);
    setAcmeActiveTabId("tA");
    render(<TabBar />);
    expect(state.updateTab).toHaveBeenCalledWith("tA", { title: "MUL-1: Fixed" });
    expect(state.updateTab).toHaveBeenCalledWith("tB", { title: "MUL-1: Fixed" });
    expect(state.updateTab).toHaveBeenCalledTimes(2);
    expect(useTabPresentation).toHaveBeenCalledWith("/acme/issues/i1", "Issues", { fetch: true });
  });

  it("does not persist loading placeholders for active or background tabs", () => {
    pres.title = "Issue";
    pres.titleResolved = false;
    setAcmeTabs([
      { id: "tA", url: "/acme/issues/i1", title: "Saved", pinned: false },
      { id: "tB", url: "/acme/issues/i2", title: "", pinned: false },
    ]);
    render(<TabBar />);
    expect(state.updateTab).not.toHaveBeenCalled();
  });

  it("does not re-persist when the resolved title already matches (no loop)", () => {
    render(<TabBar />);
    expect(state.updateTab).not.toHaveBeenCalled();
  });
});

describe("TabBar pill chrome", () => {
  const pillOf = (label: string, getByLabelText: (text: string) => HTMLElement) =>
    getByLabelText(label).closest("[data-tab-frame]")?.querySelector(".rounded-lg");

  // The active pill is the content card's material, so it reads as that
  // card's tab while standing apart from it on the title bar.
  it("paints the active tab with the content card's surface", () => {
    const { getByLabelText } = render(<TabBar />);
    expect(pillOf("Issues", getByLabelText)).toHaveClass(
      "bg-page-canvas",
      "ring-surface-border",
      "shadow-[var(--surface-shadow)]",
    );
  });

  it("keeps inactive tabs as lighter pills without the card's edge", () => {
    const { getByLabelText } = render(<TabBar />);
    const pill = pillOf("Projects", getByLabelText);
    expect(pill).toHaveClass("bg-page-canvas/50");
    expect(pill).not.toHaveClass("ring-surface-border");
  });
});

describe("TabBar overflow", () => {
  it("keeps tabs readable in a bounded horizontal scroller", () => {
    setAcmeTabs(Array.from({ length: 8 }, (_, index) => ({
      id: `t${index}`,
      url: `/acme/tab-${index}`,
      title: `Tab ${index}`,
      pinned: index === 0,
    })));

    const { container, getByLabelText } = render(<TabBar />);
    const tabBar = container.firstElementChild;
    const tabScroller = container.querySelector("[data-tab-scroll-container]");

    expect(tabBar).toHaveClass("min-w-0", "max-w-full");
    expect(tabScroller).toHaveClass(
      "min-w-0",
      "no-scrollbar",
      "overflow-x-auto",
      "overflow-y-hidden",
    );
    expect(getByLabelText("Tab 1").closest("[data-tab-frame]")).toHaveClass(
      "w-56",
      "min-w-32",
    );

    const newTabButton = getByLabelText("New tab");
    expect(tabScroller).not.toContainElement(newTabButton);
  });

  it("uses a directional mask instead of a visible scrollbar", async () => {
    const tabScroller = document.createElement("div");
    Object.defineProperties(tabScroller, {
      clientWidth: { configurable: true, value: 320 },
      scrollWidth: { configurable: true, value: 960 },
    });
    const tabScrollRef = { current: tabScroller };
    const { result } = renderHook(() =>
      useScrollFade(tabScrollRef, 24, "horizontal"),
    );

    tabScroller.scrollLeft = 0;
    fireEvent.scroll(tabScroller);

    await waitFor(() => {
      expect(result.current?.maskImage).toBe(
        "linear-gradient(to right, black 0%, black calc(100% - 24px), transparent 100%)",
      );
    });

    tabScroller.scrollLeft = 240;
    fireEvent.scroll(tabScroller);

    await waitFor(() => {
      expect(result.current?.maskImage).toBe(
        "linear-gradient(to right, transparent 0%, black 24px, black calc(100% - 24px), transparent 100%)",
      );
    });
  });

  it("scrolls only the tab strip when the active tab moves out of view", () => {
    setAcmeTabs(Array.from({ length: 6 }, (_, index) => ({
      id: `t${index}`,
      url: `/acme/tab-${index}`,
      title: `Tab ${index}`,
      pinned: false,
    })));
    setAcmeActiveTabId("t0");

    const { container, getByLabelText, rerender } = render(<TabBar />);
    const tabScroller = container.querySelector(
      "[data-tab-scroll-container]",
    ) as HTMLDivElement;
    const lastTab = getByLabelText("Tab 5");

    vi.spyOn(tabScroller, "getBoundingClientRect").mockReturnValue({
      left: 100,
      right: 420,
    } as DOMRect);
    vi.spyOn(lastTab, "getBoundingClientRect").mockReturnValue({
      left: 450,
      right: 578,
    } as DOMRect);
    Object.defineProperties(tabScroller, {
      clientWidth: { configurable: true, value: 320 },
      scrollWidth: { configurable: true, value: 960 },
    });
    tabScroller.scrollLeft = 40;

    setAcmeActiveTabId("t5");
    rerender(englishTabBar());

    expect(tabScroller.scrollLeft).toBe(222);
  });

  it("smoothly reveals a newly added active tab", () => {
    setAcmeTabs(Array.from({ length: 6 }, (_, index) => ({
      id: `t${index}`,
      url: `/acme/tab-${index}`,
      title: `Tab ${index}`,
      pinned: false,
    })));
    setAcmeActiveTabId("t0");

    const rectSpy = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockImplementation(function (this: HTMLElement) {
        if (this.matches("[data-tab-scroll-container]")) {
          return { left: 100, right: 420 } as DOMRect;
        }
        if (this.matches('[data-tab-id="t6"]')) {
          return { left: 450, right: 578 } as DOMRect;
        }
        return { left: 120, right: 248 } as DOMRect;
      });

    const { container, getByLabelText, rerender } = render(<TabBar />);
    const tabScroller = container.querySelector(
      "[data-tab-scroll-container]",
    ) as HTMLDivElement;
    Object.defineProperties(tabScroller, {
      clientWidth: { configurable: true, value: 320 },
      scrollWidth: { configurable: true, value: 960 },
    });
    tabScroller.scrollLeft = 40;
    const scrollTo = vi.fn(({ left }: ScrollToOptions) => {
      if (typeof left === "number") tabScroller.scrollLeft = left;
    });
    Object.defineProperty(tabScroller, "scrollTo", {
      configurable: true,
      value: scrollTo,
    });

    setAcmeTabs([
      ...acmeTabs(),
      {
        id: "t6",
        url: "/acme/tab-6",
        title: "Tab 6",
        pinned: false,
      },
    ]);
    setAcmeActiveTabId("t6");
    rerender(englishTabBar());

    expect(getByLabelText("Tab 6")).toHaveAttribute(
      "data-tab-entering",
      "true",
    );
    expect(scrollTo).toHaveBeenCalledWith({ left: 222, behavior: "smooth" });
    rectSpy.mockRestore();
  });

  it("keeps background additions offscreen and acknowledges them at the edge", () => {
    setAcmeTabs(Array.from({ length: 6 }, (_, index) => ({
      id: `t${index}`,
      url: `/acme/tab-${index}`,
      title: `Tab ${index}`,
      pinned: false,
    })));
    setAcmeActiveTabId("t0");

    const rectSpy = vi
      .spyOn(HTMLElement.prototype, "getBoundingClientRect")
      .mockImplementation(function (this: HTMLElement) {
        if (this.matches("[data-tab-scroll-container]")) {
          return { left: 100, right: 420 } as DOMRect;
        }
        if (this.matches('[data-tab-id="t6"]')) {
          return { left: 450, right: 578 } as DOMRect;
        }
        return { left: 120, right: 248 } as DOMRect;
      });

    const { container, rerender } = render(<TabBar />);
    const tabScroller = container.querySelector(
      "[data-tab-scroll-container]",
    ) as HTMLDivElement;
    Object.defineProperties(tabScroller, {
      clientWidth: { configurable: true, value: 320 },
      scrollWidth: { configurable: true, value: 960 },
    });
    tabScroller.scrollLeft = 40;
    const scrollTo = vi.fn();
    Object.defineProperty(tabScroller, "scrollTo", {
      configurable: true,
      value: scrollTo,
    });

    setAcmeTabs([
      ...acmeTabs(),
      {
        id: "t6",
        url: "/acme/tab-6",
        title: "Tab 6",
        pinned: false,
      },
    ]);
    rerender(englishTabBar());

    expect(tabScroller.scrollLeft).toBe(40);
    expect(scrollTo).not.toHaveBeenCalled();
    expect(
      container.querySelector('[data-new-tab-edge-feedback="true"]'),
    ).toBeInTheDocument();
    rectSpy.mockRestore();
  });
});

describe("TabBar click activation", () => {
  // M-519: the strip projects the URL in the same transition as the store
  // write instead of waiting for the router sync effect to notice the change.
  it("projects the activated tab URL through the host callback", async () => {
    const onTabActivate = vi.fn<(url: string) => void>();
    const { getByRole } = render(
      <TabBar host={{ ...testHost, onTabActivate }} />,
    );

    fireEvent.click(getByRole("button", { name: "Projects" }));

    expect(state.setActiveTab).toHaveBeenCalledWith("tB");
    await waitFor(() => {
      expect(onTabActivate).toHaveBeenCalledWith("/acme/projects");
    });
  });

  // M-519: every open tab's route is warmed on mount/order change, and a
  // pointer press or hover warms it before the click lands.
  it("prefetches open tabs on mount and on pointer intent", () => {
    state.prefetch.mockClear();
    const { getByRole } = render(<TabBar />);

    expect(state.prefetch).toHaveBeenCalledWith("/acme/issues");
    expect(state.prefetch).toHaveBeenCalledWith("/acme/projects");

    state.prefetch.mockClear();
    const project = getByRole("button", { name: "Projects" });
    fireEvent.pointerEnter(project);
    expect(state.prefetch).toHaveBeenCalledWith("/acme/projects");

    state.prefetch.mockClear();
    fireEvent.pointerDown(project, { button: 0, isPrimary: true });
    expect(state.prefetch).toHaveBeenCalledWith("/acme/projects");
  });

  // electron/electron#55100: in macOS native full screen on a secondary
  // display, a press near the top of the window is followed by one pointermove
  // offset by that display's position, without the pointer moving.
  it("switches tabs when a press is followed by a far-off stray pointermove", () => {
    const { getByRole } = render(<TabBar />);
    const tab = getByRole("button", { name: "Projects" });

    fireEvent.pointerDown(tab, {
      button: 0,
      isPrimary: true,
      clientX: 300,
      clientY: 16,
    });
    fireEvent.pointerMove(document, { clientX: 708, clientY: 998 });
    fireEvent.pointerUp(document, { clientX: 300, clientY: 16 });
    fireEvent.click(tab);

    expect(state.setActiveTab).toHaveBeenCalledWith("tB");
  });
});

describe("TabBar context menu", () => {
  it("opens an issue-detail tab as a dedicated window", async () => {
    setAcmeTabs([
      {
        id: "tA",
        url: "/acme/issues/issue-1?comment=comment-1",
        title: "MUL-1: Fix tabs",
        pinned: false,
      },
    ]);

    const { findByText, getByLabelText } = renderTabBar(testHost);
    fireEvent.contextMenu(getByLabelText("MUL-1: Fix tabs"));
    fireEvent.click(await findByText("Open as new window"));

    expect(state.openIssueWindow).toHaveBeenCalledWith({
      path: "/acme/issues/issue-1?comment=comment-1",
      title: "MUL-1: Fix tabs",
    });
  });

  it("does not offer a dedicated window for non-issue tabs", async () => {
    setAcmeTabs([
      {
        id: "tA",
        url: "/acme/issues",
        title: "Issues",
        pinned: false,
      },
    ]);

    const { findByText, getByLabelText, queryByText } = render(<TabBar />);
    fireEvent.contextMenu(getByLabelText("Issues"));
    await findByText("Pin tab");

    expect(queryByText("Open as new window")).toBeNull();
  });

  it("closes other tabs from the context menu", async () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: true },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
      { id: "tC", url: "/acme/agents", title: "Agents", pinned: false },
    ]);

    const { findByText, getByLabelText } = render(<TabBar />);
    fireEvent.contextMenu(getByLabelText("Projects"));
    fireEvent.click(await findByText("Close other tabs"));

    expect(state.closeOtherTabs).toHaveBeenCalledWith("tB");
  });

  it("closes the tabs to the right, and only offers it when one would close", async () => {
    setAcmeTabs([
      { id: "tA", url: "/acme/issues", title: "Issues", pinned: false },
      { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
      { id: "tC", url: "/acme/agents", title: "Agents", pinned: true },
    ]);

    const { findByRole, getByLabelText, unmount } = render(<TabBar />);
    fireEvent.contextMenu(getByLabelText("Issues"));
    fireEvent.click(await findByRole("menuitem", { name: "Close tabs to the right" }));
    expect(state.closeTabsToRight).toHaveBeenCalledWith("tA");
    unmount();

    // Only a pinned tab sits to the right of Projects.
    const second = render(<TabBar />);
    fireEvent.contextMenu(second.getByLabelText("Projects"));
    expect(await second.findByRole("menuitem", { name: "Close tabs to the right" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
  });

});

describe("TabBar locale", () => {
  const menus = {
    "zh-Hans": {
      pin: "固定标签页",
      unpin: "取消固定标签页",
      close: "关闭标签页",
      closeOthers: "关闭其他标签页",
      openWindow: "在新窗口打开",
      newTab: "新建标签页",
      pinned: "Issues（已固定）",
    },
    "zh-Hant": {
      pin: "固定標籤頁",
      unpin: "取消固定標籤頁",
      close: "關閉標籤頁",
      closeOthers: "關閉其他標籤頁",
      openWindow: "在新視窗開啟",
      newTab: "新建標籤頁",
      pinned: "Issues（已固定）",
    },
    ja: {
      pin: "タブをピン留め",
      unpin: "タブのピン留めを解除",
      close: "タブを閉じる",
      closeOthers: "他のタブを閉じる",
      openWindow: "新しいウィンドウで開く",
      newTab: "新しいタブ",
      pinned: "Issues（ピン留め）",
    },
    ko: {
      pin: "탭 고정",
      unpin: "탭 고정 해제",
      close: "탭 닫기",
      closeOthers: "다른 탭 닫기",
      openWindow: "새 창에서 열기",
      newTab: "새 탭",
      pinned: "Issues (고정됨)",
    },
    fr: {
      pin: "Épingler l'onglet",
      unpin: "Désépingler l'onglet",
      close: "Fermer l'onglet",
      closeOthers: "Fermer les autres onglets",
      openWindow: "Ouvrir dans une nouvelle fenêtre",
      newTab: "Nouvel onglet",
      pinned: "Issues (épinglé)",
    },
    es: {
      pin: "Fijar pestaña",
      unpin: "Dejar de fijar pestaña",
      close: "Cerrar pestaña",
      closeOthers: "Cerrar las demás pestañas",
      openWindow: "Abrir en ventana nueva",
      newTab: "Pestaña nueva",
      pinned: "Issues (fijada)",
    },
    ru: {
      pin: "Закрепить вкладку",
      unpin: "Открепить вкладку",
      close: "Закрыть вкладку",
      closeOthers: "Закрыть другие вкладки",
      openWindow: "Открыть в новом окне",
      newTab: "Новая вкладка",
      pinned: "Issues (закреплено)",
    },
    "pt-BR": {
      pin: "Fixar aba",
      unpin: "Desafixar aba",
      close: "Fechar aba",
      closeOthers: "Fechar outras abas",
      openWindow: "Abrir em nova janela",
      newTab: "Nova aba",
      pinned: "Issues (fixada)",
    },
  } as const satisfies Record<
    Exclude<SupportedLocale, "en">,
    {
      pin: string;
      unpin: string;
      close: string;
      closeOthers: string;
      openWindow: string;
      newTab: string;
      pinned: string;
    }
  >;

  for (const [locale, copy] of Object.entries(menus)) {
    it(`renders the tab menu in ${locale}, not English`, async () => {
      setAcmeTabs([
        {
          id: "tA",
          url: "/acme/issues/issue-1",
          title: "Issues",
          pinned: true,
        },
        { id: "tB", url: "/acme/projects", title: "Projects", pinned: false },
      ]);

      const { findByText, getByLabelText, queryByText } = render(
        <TabBar host={testHost} />,
        locale as Exclude<SupportedLocale, "en">,
      );

      expect(getByLabelText(copy.newTab)).toBeInTheDocument();
      expect(getByLabelText(copy.pinned)).toBeInTheDocument();
      expect(getByLabelText(copy.unpin)).toBeInTheDocument();
      expect(getByLabelText(copy.pin)).toBeInTheDocument();

      fireEvent.contextMenu(getByLabelText("Projects"));
      expect(await findByText(copy.pin)).toBeInTheDocument();
      expect(await findByText(copy.close)).toBeInTheDocument();
      expect(await findByText(copy.closeOthers)).toBeInTheDocument();
      expect(queryByText("Pin tab")).toBeNull();
      expect(queryByText("Close tab")).toBeNull();
      expect(queryByText("Close other tabs")).toBeNull();

      fireEvent.contextMenu(getByLabelText(copy.pinned));
      expect(await findByText(copy.unpin)).toBeInTheDocument();
      expect(await findByText(copy.openWindow)).toBeInTheDocument();
      expect(queryByText("Unpin tab")).toBeNull();
      expect(queryByText("Open as new window")).toBeNull();
    });
  }
});

// M-413 round 5: a chat conversation is an ordinary tab of the one strip. It
// sits in strip order with the page tabs, closes like them, and carries its
// running/unread state on its own tab instead of in a second chip row.
describe("TabBar chat conversations as ordinary tabs", () => {
  const chatTabsSeed = [
    { id: "tA", url: "/acme/issues", title: "Issues", pinned: false },
    { id: "tC", url: "/acme/chat?session=one", title: "Weekly report", pinned: false },
    { id: "tD", url: "/acme/chat?session=two", title: "Read and done", pinned: false },
  ];

  function tabFrames(container: HTMLElement): (HTMLElement | null)[] {
    return Array.from(container.querySelectorAll<HTMLElement>("[data-tab-id]"));
  }

  it("renders chats in strip order with no divider and no chip strip", () => {
    setAcmeTabs(chatTabsSeed);
    const { container, getByLabelText } = render(<TabBar compact />);

    expect(tabFrames(container).map((frame) => frame?.dataset.tabId)).toEqual([
      "tA",
      "tC",
      "tD",
    ]);
    expect(container.querySelector('[data-tab-zone-divider]')).toBeNull();
    expect(container.querySelector("[data-chat-tab]")).toBeNull();
    // A chat tab title is the session title, like any other tab's title.
    expect(getByLabelText("Weekly report")).toBeInTheDocument();
  });

  it("closes only the chat tab whose X was pressed", () => {
    setAcmeTabs(chatTabsSeed);
    const { getByLabelText } = render(<TabBar compact />);

    const frame = getByLabelText("Weekly report").closest("[data-tab-id]");
    const close = frame?.querySelector('[aria-label="Close tab"]');
    fireEvent.click(close!);

    expect(state.closeTab).toHaveBeenCalledWith("tC");
    expect(state.closeTab).toHaveBeenCalledTimes(1);
  });

  it("closes only the chat tab on middle click", () => {
    setAcmeTabs(chatTabsSeed);
    const { getByLabelText } = render(<TabBar compact />);

    // Browser convention: a middle click closes the tab. `fireEvent` has no
    // auxClick helper in this version, so dispatch the native event the
    // button's onAuxClick listener receives.
    fireEvent(
      getByLabelText("Read and done"),
      new MouseEvent("auxclick", { bubbles: true, button: 1 }),
    );

    expect(state.closeTab).toHaveBeenCalledWith("tD");
    expect(state.closeTab).toHaveBeenCalledTimes(1);
  });

  it("marks a running conversation with a spinner and an unread one with a dot", () => {
    chatData.sessions = [{ id: "two", has_unread: true }];
    chatData.tasks = [{ chat_session_id: "one" }];
    setAcmeTabs(chatTabsSeed);
    const { container, getByLabelText } = render(<TabBar compact />);

    const running = getByLabelText("Weekly report, Running").closest("[data-tab-id]");
    expect(running?.getAttribute("data-chat-tab-state")).toBe("running");
    expect(running?.querySelector("[data-chat-tab-running]")).not.toBeNull();

    const unread = getByLabelText("Read and done, Unread").closest("[data-tab-id]");
    expect(unread?.getAttribute("data-chat-tab-state")).toBe("unread");
    expect(unread?.querySelector("[data-chat-tab-unread]")).not.toBeNull();

    // A page tab gains no chat decoration at all.
    expect(
      getByLabelText("Issues").closest("[data-tab-id]")?.hasAttribute("data-chat-tab-state"),
    ).toBe(false);
    expect(tabFrames(container)).toHaveLength(3);
  });
});
