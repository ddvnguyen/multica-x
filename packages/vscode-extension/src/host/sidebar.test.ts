// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from "vitest";
// The webview bundles only exist after `vite build` (absent in CI); the
// assertions cover state, badge and posted messages, not the HTML.
vi.mock("./html", () => ({ renderWebviewHtml: () => "<html></html>" }));
import {
  __context,
  __resolveSidebarView,
  __resetWindowState,
  __windowState,
} from "../../test/vscode";
import {
  SIDEBAR_VIEW_IDS,
  SidebarHost,
  refreshBadges,
} from "./sidebar";
import { STORAGE_KEY } from "./config";
import * as api from "./api";
import type { SidebarMessage } from "../shared/protocol";

function panels() {
  return {
    opened: [] as Array<{ route: { view: string }; activate?: boolean }>,
    async open(route: { view: string }, options?: { activate?: boolean }) {
      this.opened.push({ route, activate: options?.activate });
    },
  };
}

function host(area: "work" | "docs" | "team" = "work", context?: unknown, manager?: unknown) {
  return new SidebarHost((context ?? __context()) as never, area, () => {}, {
    panels: () => manager as never,
  });
}

beforeEach(() => {
  __resetWindowState();
  vi.restoreAllMocks();
});

describe("SidebarHost registration (one view per Activity Bar container)", () => {
  it("registers the Work, Docs and Team views under their own containers", () => {
    const hosts = (["work", "docs", "team"] as const).map((area) =>
      host(area).register(),
    );
    expect(Object.keys(__windowState.registeredViews).sort()).toEqual(
      [SIDEBAR_VIEW_IDS.work, SIDEBAR_VIEW_IDS.docs, SIDEBAR_VIEW_IDS.team].sort(),
    );
    for (const h of hosts) h.dispose();
  });

  it("keeps no per-area host state: collapse persists through the shared store", async () => {
    // The dead path is gone: no per-area state key, no `setCollapsed`, no
    // `collapsed` in the boot payload, no `sidebar-set-collapsed` message.
    const sidebar = await import("./sidebar");
    expect("sidebarStateKey" in sidebar).toBe(false);
    expect(typeof (SidebarHost.prototype as { setCollapsed?: unknown }).setCollapsed).toBe(
      "undefined",
    );
    const context = __context() as never;
    // Collapse rides `storage-set` like every other `HostStorageProvider`
    // write: the webview reads it back from boot storage, and the host posts
    // nothing to the view in return.
    const work = host("work", context);
    work.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    const onMessage = (
      work as unknown as {
        onMessage: (message: { kind: string; key?: string; value?: string }) => Promise<void>;
      }
    ).onMessage.bind(work);
    await onMessage({ kind: "storage-set", key: "sidebar:work:inbox", value: "1" });
    const stored = (
      context as { globalState: { get: (key: string) => Record<string, string> } }
    ).globalState.get(STORAGE_KEY);
    expect(stored["sidebar:work:inbox"]).toBe("1");
    work.dispose();
  });
});

describe("SidebarHost tabs (highlight only, never follows)", () => {
  it("posts the active tab's route so the side bar highlights that row", () => {
    const h = host();
    h.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    h.setActiveTab({ route: { view: "issue", issueId: "M-1" }, slug: "moct" });
    expect(__windowState.postedToSidebar).toEqual([
      { kind: "active-tab", route: { view: "issue", issueId: "M-1" }, slug: "moct" },
    ]);
    h.dispose();
  });

  it("clears the highlight when no Multica tab is active", () => {
    const h = host();
    h.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    h.setActiveTab(null);
    expect(__windowState.postedToSidebar).toEqual([
      { kind: "active-tab", route: null, slug: "" },
    ]);
    h.dispose();
  });

  it("opens the tab the side bar row names and never opens one itself", async () => {
    const manager = panels();
    const context = __context() as never;
    const h = host("work", context, manager);
    h.register();
    const view = __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    const listeners: Array<(message: { kind: string; route?: { view: string } }) => void> = [];
    view.webview.onDidReceiveMessage((message) => {
      for (const listener of listeners) listener(message as { kind: string; route?: { view: string } });
    });
    // The view resolves with a boot render; drive the row click directly.
    // A failing-before test for the relay: the side bar speaks the same
    // bridge protocol as the panels, so its queries reach Multica.
    await (
      h as unknown as {
        onMessage: (message: { kind: string; route?: { view: string } }) => Promise<void>;
      }
    ).onMessage({ kind: "sidebar-open-route", route: { view: "inbox" } });
    expect(manager.opened).toEqual([{ route: { view: "inbox" }, activate: true }]);
    // A press icon is a container switch, not a tab: the host opens nothing.
    expect(manager.opened).toHaveLength(1);
    h.dispose();
  });
});

describe("SidebarHost review items (M-740 round 4, folded into rev-4)", () => {
  it("persists panel storage writes so the tree state survives reload", async () => {
    const { STORAGE_KEY } = await import("./config");
    const context = __context() as never;
    const h = host("work", context);
    h.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    const onMessage = (
      h as unknown as {
        onMessage: (message: { kind: string; key?: string; value?: string }) => Promise<void>;
      }
    ).onMessage.bind(h);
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
    h.dispose();
  });

  it("round-trips collapse flags through the shared store, not a host message", async () => {
    // The dead path is gone end to end: `SidebarMessage` carries only
    // `sidebar-open-route` and `sidebar-reload`; assigning the removed
    // `sidebar-set-collapsed` kind is a type error.
    const onlyLive: SidebarMessage[] = [
      { kind: "sidebar-open-route", route: { view: "inbox" } },
      { kind: "sidebar-reload" },
    ];
    expect(onlyLive).toHaveLength(2);
    const context = __context() as never;
    const h = host("work", context);
    h.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    __windowState.postedToSidebar.length = 0;
    const onMessage = (
      h as unknown as {
        onMessage: (message: { kind: string; key?: string; value?: string; section?: string; collapsed?: boolean }) => Promise<void>;
      }
    ).onMessage.bind(h);
    // Collapse rides `storage-set` like every other `HostStorageProvider`
    // write: the webview reads it back from boot storage, and the host posts
    // nothing to the view in return.
    await onMessage({ kind: "storage-set", key: "sidebar:work:inbox", value: "1" });
    const stored = (
      context as { globalState: { get: (key: string) => Record<string, string> } }
    ).globalState.get(STORAGE_KEY);
    expect(stored["sidebar:work:inbox"]).toBe("1");
    // The host no longer answers section collapse itself: sending the
    // removed message kind is ignored, never a per-section post back.
    await onMessage({ kind: "sidebar-set-collapsed", section: "inbox", collapsed: true });
    expect(__windowState.postedToSidebar).toEqual([]);
    await onMessage({ kind: "storage-delete", key: "sidebar:work:inbox" });
    h.dispose();
  });

  it("opens http(s) links externally and surfaces notifications", async () => {
    const context = __context() as never;
    const h = host("work", context);
    h.register();
    __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    const onMessage = (
      h as unknown as {
        onMessage: (message: { kind: string; url?: string; level?: string; message?: string }) => Promise<void>;
      }
    ).onMessage.bind(h);
    await onMessage({ kind: "open-external", url: "https://example.com/w/moct/issues" });
    expect(__windowState.openedExternal).toHaveLength(1);
    await onMessage({ kind: "open-external", url: "vscode://evil" });
    expect(__windowState.openedExternal).toHaveLength(1);
    await onMessage({ kind: "notify", level: "error", message: "boom" });
    expect(__windowState.shownMessages).toEqual([{ level: "error", message: "boom" }]);
    h.dispose();
  });

  it("boots signed out when no token exists and carries the active panel route", async () => {
    const { __setConfig } = await import("../../test/vscode");
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const context = __context() as never;
    const manager = { activeRoute: () => ({ view: "inbox" as const }) };
    const h = host("work", context, manager);
    // `renderWebviewHtml` is mocked to static HTML in this file, so assert on
    // the boot payload the host builds, not the document text.
    const boot = await (
      h as unknown as {
        boot: () => Promise<{
          signedIn: boolean;
          route: { view: string };
          sidebar?: { area: string; activeRoute: { view: string } | null };
        }>;
      }
    ).boot();
    expect(boot.signedIn).toBe(false);
    expect(boot.route).toEqual({ view: "inbox" });
    expect(boot.sidebar?.area).toBe("work");
    expect(boot.sidebar?.activeRoute).toEqual({ view: "inbox" });
    h.dispose();
  });

  it("registers one message listener per view, not one per render", async () => {
    const context = __context() as never;
    const h = host("work", context);
    h.register();
    const view = __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    let listeners = 0;
    const original = view.webview.onDidReceiveMessage;
    view.webview.onDidReceiveMessage = ((listener: (message: never) => void) => {
      listeners += 1;
      return original(listener);
    }) as typeof original;
    const onMessage = (
      h as unknown as {
        onMessage: (message: { kind: string }) => Promise<void>;
      }
    ).onMessage.bind(h);
    await onMessage({ kind: "sidebar-reload" });
    await onMessage({ kind: "sidebar-reload" });
    expect(listeners).toBe(0);
    h.dispose();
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
    const h = host("docs", context);
    h.register();
    const view = __resolveSidebarView(SIDEBAR_VIEW_IDS.docs);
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
      h as unknown as {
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
    h.dispose();
  });
});

describe("SidebarHost badges (Work only; Docs and Team never badge)", () => {
  it("paints unread + pending on the Work view and clears on failure", async () => {
    const context = __context() as never;
    const h = host("work", context);
    h.register();
    const view = __resolveSidebarView(SIDEBAR_VIEW_IDS.work);
    vi.spyOn(api, "getUnreadCount").mockResolvedValue(148);
    vi.spyOn(api, "listDecisions").mockResolvedValue({ items: [], pending_count: 7 } as never);
    const counts = await refreshBadges(context, h);
    expect(counts).toEqual({ unread: 148, pending: 7, ok: true });
    expect(view.badge).toEqual({ value: 155, tooltip: "148 unread · 7 pending decisions" });
    vi.spyOn(api, "getUnreadCount").mockRejectedValue(new Error("offline"));
    vi.spyOn(api, "listDecisions").mockRejectedValue(new Error("offline"));
    await refreshBadges(context, h);
    expect(view.badge).toBeUndefined();
    h.dispose();
  });

  it("never badges the Docs or Team views", async () => {
    const context = __context() as never;
    for (const area of ["docs", "team"] as const) {
      const h = host(area, context);
      h.register();
      const view = __resolveSidebarView(SIDEBAR_VIEW_IDS[area]);
      await refreshBadges(context, undefined);
      h.setBadge(148, 7);
      expect(view.badge).toBeUndefined();
      h.dispose();
    }
  });
});
