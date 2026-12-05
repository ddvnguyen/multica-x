// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from "vitest";
// The webview bundles only exist after `vite build` (absent in CI); the
// assertions cover state, badge and posted messages, not the HTML.
vi.mock("./html", () => ({ renderWebviewHtml: () => "<html></html>" }));
import { __context, __resolveSidebarView, __resetWindowState, __windowState } from "../../test/vscode";
import {
  SIDEBAR_AREAS,
  SIDEBAR_STATE_KEY,
  SIDEBAR_VIEW_ID,
  SidebarHost,
  refreshBadges,
  resolveSidebarDecisionTitles,
} from "./sidebar";
import * as api from "./api";

function panels() {
  return {
    opened: [] as Array<{ route: { view: string }; activate?: boolean }>,
    async open(route: { view: string }, options?: { activate?: boolean }) {
      this.opened.push({ route, activate: options?.activate });
    },
  };
}

beforeEach(() => {
  __resetWindowState();
  vi.restoreAllMocks();
});

describe("SidebarHost registration (replaces the native trees)", () => {
  it("registers one webview view under the Multica container", () => {
    const host = new SidebarHost(__context() as never, () => {}, { panels: () => undefined });
    host.register();
    expect(Object.keys(__windowState.registeredViews)).toEqual([SIDEBAR_VIEW_ID]);
    host.dispose();
  });

  it("defaults to the Work area and persists the selected area globally", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    await host.selectArea("docs");
    const saved = (context as { globalState: { get: (key: string) => { area: string } } }).globalState.get(
      SIDEBAR_STATE_KEY,
    );
    expect(saved.area).toBe("docs");
    // An unknown area never overwrites the selection.
    await host.selectArea("settings");
    const kept = (context as { globalState: { get: (key: string) => { area: string } } }).globalState.get(
      SIDEBAR_STATE_KEY,
    );
    expect(kept.area).toBe("docs");
    host.dispose();
  });

  it("exposes the five header areas, without Settings in this slice", () => {
    expect([...SIDEBAR_AREAS]).toEqual(["work", "docs", "team", "decisions", "autopilots"]);
  });

  it("sets the sidebar area context key so the selected icon renders filled", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    await host.selectArea("team");
    expect(__windowState.executedCommands).toEqual([
      { command: "setContext", args: ["multica.sidebarArea", "team"] },
    ]);
    host.dispose();
  });
});

describe("SidebarHost tabs (active route sync)", () => {
  it("posts the active tab's route so the side bar highlights that row", () => {
    const host = new SidebarHost(__context() as never, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    host.setActiveTab({ route: { view: "issue", issueId: "M-1" }, slug: "moct" });
    expect(__windowState.postedToSidebar).toEqual([
      { kind: "active-tab", route: { view: "issue", issueId: "M-1" }, slug: "moct" },
    ]);
    host.dispose();
  });

  it("clears the highlight when no Multica tab is active", () => {
    const host = new SidebarHost(__context() as never, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    host.setActiveTab(null);
    expect(__windowState.postedToSidebar).toEqual([
      { kind: "active-tab", route: null, slug: "" },
    ]);
    host.dispose();
  });

  it("opens the tab the side bar row names", async () => {
    const manager = panels();
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => manager as never });
    host.register();
    const view = __resolveSidebarView();
    const listeners: Array<(message: { kind: string; route?: { view: string } }) => void> = [];
    view.webview.onDidReceiveMessage((message) => {
      for (const listener of listeners) listener(message as { kind: string; route?: { view: string } });
    });
    // The view resolves with a boot render; drive the row click directly.
    // A failing-before test for the relay: the side bar speaks the same
    // bridge protocol as the panels, so its queries reach Multica.
    await (
      host as unknown as {
        onMessage: (message: { kind: string; route?: { view: string } }) => Promise<void>;
      }
    ).onMessage({ kind: "sidebar-open-route", route: { view: "inbox" } });
    expect(manager.opened).toEqual([{ route: { view: "inbox" }, activate: true }]);
    host.dispose();
  });
});
describe("SidebarHost review items (M-740 round 4)", () => {
  it("persists panel storage writes so the tree state survives reload", async () => {
    const { STORAGE_KEY } = await import("./config");
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    const onMessage = (
      host as unknown as {
        onMessage: (message: { kind: string; key?: string; value?: string }) => Promise<void>;
      }
    ).onMessage.bind(host);
    await onMessage({ kind: "storage-set", key: "multica_sidebar_tree:w", value: "{}" });
    const stored = (
      context as { globalState: { get: (key: string) => Record<string, string> } }
    ).globalState.get(STORAGE_KEY);
    expect(stored["multica_sidebar_tree:w"]).toBe("{}");
    await onMessage({ kind: "storage-delete", key: "multica_sidebar_tree:w" });
    const cleared = (
      context as { globalState: { get: (key: string) => Record<string, string> } }
    ).globalState.get(STORAGE_KEY);
    expect("multica_sidebar_tree:w" in cleared).toBe(false);
    host.dispose();
  });

  it("pushes section collapse to the open view so the preference sticks", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    __windowState.postedToSidebar.length = 0;
    await host.setCollapsed("inbox", true);
    expect(__windowState.postedToSidebar).toEqual([
      { kind: "collapsed", section: "inbox", collapsed: true },
    ]);
    const saved = (
      context as { globalState: { get: (key: string) => { collapsed: Record<string, boolean> } } }
    ).globalState.get(SIDEBAR_STATE_KEY);
    expect(saved.collapsed).toEqual({ inbox: true });
    host.dispose();
  });

  it("opens http(s) links externally and surfaces notifications", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    __resolveSidebarView();
    const onMessage = (
      host as unknown as {
        onMessage: (message: { kind: string; url?: string; level?: string; message?: string }) => Promise<void>;
      }
    ).onMessage.bind(host);
    await onMessage({ kind: "open-external", url: "https://example.com/w/moct/issues" });
    expect(__windowState.openedExternal).toHaveLength(1);
    await onMessage({ kind: "open-external", url: "vscode://evil" });
    expect(__windowState.openedExternal).toHaveLength(1);
    await onMessage({ kind: "notify", level: "error", message: "boom" });
    expect(__windowState.shownMessages).toEqual([{ level: "error", message: "boom" }]);
    host.dispose();
  });

  it("boots signed out when no token exists and carries the active panel route", async () => {
    const { __setConfig } = await import("../../test/vscode");
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const context = __context() as never;
    const manager = { activeRoute: () => ({ view: "inbox" as const }) };
    const host = new SidebarHost(context, () => {}, { panels: () => manager as never });
    // `renderWebviewHtml` is mocked to static HTML in this file, so assert on
    // the boot payload the host builds, not the document text.
    const boot = await (
      host as unknown as {
        boot: (state: { area: string; collapsed: Record<string, boolean> }) => Promise<{
          signedIn: boolean;
          route: { view: string };
          sidebar?: { activeRoute: { view: string } | null };
        }>;
      }
    ).boot({ area: "work", collapsed: {} });
    expect(boot.signedIn).toBe(false);
    expect(boot.route).toEqual({ view: "inbox" });
    expect(boot.sidebar?.activeRoute).toEqual({ view: "inbox" });
    host.dispose();
  });

  it("registers one message listener per view, not one per render", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    const view = __resolveSidebarView();
    let listeners = 0;
    const original = view.webview.onDidReceiveMessage;
    view.webview.onDidReceiveMessage = ((listener: (message: never) => void) => {
      listeners += 1;
      return original(listener);
    }) as typeof original;
    const onMessage = (
      host as unknown as {
        onMessage: (message: { kind: string }) => Promise<void>;
      }
    ).onMessage.bind(host);
    await onMessage({ kind: "sidebar-reload" });
    await onMessage({ kind: "sidebar-reload" });
    expect(listeners).toBe(0);
    host.dispose();
  });
});

describe("SidebarHost relay (same bridge as the panels)", () => {
  it("serves the side bar's queries through the host token", async () => {
    const { __setConfig, __context } = await import("../../test/vscode");
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const base = __context() as unknown as {
      secrets: { get: () => Promise<string | undefined> };
      globalState: { get: (key: string) => unknown; update: (key: string, value: unknown) => Promise<void> };
      extensionUri: unknown;
      extensionPath: string;
      extension: { packageJSON: Record<string, unknown> };
    };
    base.secrets = { get: async () => "test-token" };
    const context = base as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    const view = __resolveSidebarView();
    const posted: unknown[] = [];
    view.webview.postMessage = (message: unknown) => {
      posted.push(message);
      return Promise.resolve(true);
    };
    // Drive a bridge http message the way the webview's fetch sends it.
    const seen: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        seen.push(String(url));
        return new Response("[]", { status: 200 });
      }),
    );
    await (
      host as unknown as {
        onMessage: (message: { kind: string; id: string; url: string; method: string; headers: Record<string, string> }) => Promise<void>;
      }
    ).onMessage({
      kind: "http",
      id: "q-1",
      url: "https://multica.vscode-bridge/api/workspaces",
      method: "GET",
      headers: {},
    });
    expect(seen.some((url) => url.includes("/api/workspaces"))).toBe(true);
    expect(posted.some((message) => (message as { kind: string }).kind === "http-result")).toBe(true);
    vi.unstubAllGlobals();
    host.dispose();
  });
});

describe("SidebarHost badges (server counts, not list lengths)", () => {
  it("paints unread + pending on the Activity Bar view and clears on failure", async () => {
    const context = __context() as never;
    const host = new SidebarHost(context, () => {}, { panels: () => undefined });
    host.register();
    const view = __resolveSidebarView();
    vi.spyOn(api, "getUnreadCount").mockResolvedValue(148);
    vi.spyOn(api, "listDecisions").mockResolvedValue({ items: [], pending_count: 7 } as never);
    const counts = await refreshBadges(context, host);
    expect(counts).toEqual({ unread: 148, pending: 7, ok: true });
    expect(view.badge).toEqual({ value: 155, tooltip: "148 unread · 7 pending decisions" });
    vi.spyOn(api, "getUnreadCount").mockRejectedValue(new Error("offline"));
    vi.spyOn(api, "listDecisions").mockRejectedValue(new Error("offline"));
    await refreshBadges(context, host);
    expect(view.badge).toBeUndefined();
    host.dispose();
  });

  it("resolves decision rows to M-123 titles, keeping raw rows on failure", async () => {
    const context = __context() as never;
    vi.spyOn(api, "getIssue").mockResolvedValue({ identifier: "M-748", title: "Move services" } as never);
    const resolved = await resolveSidebarDecisionTitles(context, [
      { issue_id: "uuid-1", issue_title: "" },
    ]);
    expect(resolved).toEqual(["M-748 · Move services"]);
    vi.spyOn(api, "getIssue").mockRejectedValue(new Error("offline"));
    const kept = await resolveSidebarDecisionTitles(context, [
      { issue_id: "uuid-2", issue_title: "" },
    ]);
    expect(kept).toEqual([undefined]);
  });
});
