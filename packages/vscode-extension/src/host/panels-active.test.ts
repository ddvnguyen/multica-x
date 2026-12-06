// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
// The webview bundle only exists after `vite build` (absent in CI); the
// assertions cover routing state, not the HTML.
vi.mock("./html", () => ({ renderWebviewHtml: () => "<html></html>" }));
import { __context, __firePanelViewState, __panels, __resetWindowState, __setConfig } from "../../test/vscode";
import { PanelManager } from "./panels";
import { Relay } from "./relay";

function log() {
  return { appendLine: () => {} } as never;
}

describe("PanelManager active route (M-740 round 4)", () => {
  it("starts with no active tab", () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    const manager = new PanelManager(__context() as never, log());
    expect(manager.activeRoute()).toBeNull();
    manager.dispose();
  });

  it("tracks the tab the user opened, and clears it on dispose", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })),
    );
    const manager = new PanelManager(__context() as never, log());
    await manager.open({ view: "board" });
    expect(manager.activeRoute()).toEqual({ view: "board" });
    await manager.open({ view: "inbox" });
    expect(manager.activeRoute()).toEqual({ view: "inbox" });
    // Background opens (restore path) must not steal the highlight.
    await manager.open({ view: "decisions" }, { activate: false });
    expect(manager.activeRoute()).toEqual({ view: "inbox" });
    const panels = __panels();
    __firePanelViewState(panels[0] as never, true);
    expect(manager.activeRoute()).toEqual({ view: "board" });
    (panels[1] as { dispose: () => void }).dispose();
    (panels[0] as { dispose: () => void }).dispose();
    expect(manager.activeRoute()).toBeNull();
    manager.dispose();
    vi.unstubAllGlobals();
  });

  it("notifies the side bar only when the active tab changes", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })),
    );
    let calls = 0;
    const manager = new PanelManager(__context() as never, log(), {
      onActiveChange: () => {
        calls += 1;
      },
    });
    await manager.open({ view: "board" });
    expect(calls).toBe(1);
    await manager.open({ view: "board" });
    expect(calls).toBe(1);
    const panels = __panels();
    __firePanelViewState(panels[0] as never, false);
    expect(calls).toBe(1);
    manager.dispose();
    vi.unstubAllGlobals();
  });

  it("forwards a second row's query to the live tab instead of dropping it", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    const manager = new PanelManager(__context() as never, log());
    await manager.open({ view: "inbox" });
    const first = __panels()[0];
    if (first === undefined) throw new Error("expected one panel");
    const seen: unknown[] = [];
    first.webview.postMessage = (message: unknown) => {
      seen.push(message);
    };
    await manager.open({ view: "inbox", query: "issue=B" });
    expect(__panels()).toHaveLength(1);
    expect(seen).toHaveLength(1);
    expect(seen[0]).toEqual({
      kind: "boot",
      payload: expect.objectContaining({ route: { view: "inbox", query: "issue=B" } }),
    });
    expect(manager.activeRoute()).toEqual({ view: "inbox", query: "issue=B" });
    manager.dispose();
  });

  it("records an in-tab route change so the highlight follows the tab", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    let calls = 0;
    const manager = new PanelManager(__context() as never, log(), {
      onActiveChange: () => {
        calls += 1;
      },
    });
    await manager.open({ view: "board" });
    expect(manager.activeRoute()).toEqual({ view: "board" });
    expect(calls).toBe(1);
    // Same-tab filter change without a focus event: the webview posts
    // `route-change`; the host records it and re-highlights.
    const messageHandler = (
      manager as unknown as {
        onMessage: (entry: unknown, message: unknown) => Promise<void>;
      }
    ).onMessage.bind(manager);
    const entries = (manager as unknown as { entries: Map<string, unknown> }).entries;
    const entry = entries.get("board");
    await messageHandler(entry, { kind: "route-change", route: { view: "board", query: "view=list" } });
    expect(manager.activeRoute()).toEqual({ view: "board", query: "view=list" });
    expect(calls).toBe(2);
    manager.dispose();
  });

  it("shares one upstream socket between panels and the side bar", async () => {
    __resetWindowState();
    const { WebSocketServer } = await import("ws");
    const server = new WebSocketServer({ port: 0 });
    try {
      const address = server.address();
      const port = typeof address === "object" && address !== null ? address.port : 0;
      __setConfig({ serverUrl: `http://127.0.0.1:${port}`, workspaceSlug: "moct" });
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })),
      );
      const context = __context() as never;
      const relay = new Relay({
        serverUrl: () => `http://127.0.0.1:${port}`,
        workspaceSlug: () => "moct",
        token: async () => "t",
        log: () => {},
      });
      const { SidebarHost } = await import("./sidebar");
      const manager = new PanelManager(context, log(), { relay: relay as never });
      const host = new SidebarHost(context, "work", () => {}, {
        panels: () => manager as never,
        relay: relay as never,
      });
      const post = () => {};
      await relay.connect(
        { kind: "ws-connect", id: "ws-1", url: "wss://multica.vscode-bridge/ws" },
        post as never,
        "p1:",
      );
      await relay.connect(
        { kind: "ws-connect", id: "ws-1", url: "wss://multica.vscode-bridge/ws" },
        post as never,
        "sidebar-work:",
      );
      expect(relay.upstreamCount()).toBe(1);
      manager.dispose();
      host.dispose();
    } finally {
      server.close();
    }
    vi.unstubAllGlobals();
  });
});
