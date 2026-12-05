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
