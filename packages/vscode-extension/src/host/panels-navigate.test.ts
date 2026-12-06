// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
// The webview bundle only exists after `vite build` (absent in CI); the
// assertions cover panel bookkeeping, not the HTML.
vi.mock("./html", () => ({ renderWebviewHtml: () => "<html></html>" }));
import { __context, __panels, __resetWindowState, __setConfig } from "../../test/vscode";
import { PanelManager } from "./panels";

function log() {
  return { appendLine: () => {} } as never;
}

function messageHandler(manager: PanelManager) {
  return (
    manager as unknown as {
      onMessage: (entry: unknown, message: unknown) => Promise<void>;
    }
  ).onMessage.bind(manager);
}

function entriesOf(manager: PanelManager) {
  return (manager as unknown as { entries: Map<string, unknown> }).entries;
}

function entryFor(manager: PanelManager, key: string) {
  return entriesOf(manager).get(key);
}

/**
 * Navigating from one page to another (M-741 slice 2 review): a `push` leaves
 * the source tab in place and opens or focuses the target, and a `replace`
 * hands the source tab over instead of leaving a tab whose key and title name
 * the old page.
 */
describe("PanelManager cross-page navigation", () => {
  it("opens another page in its own tab on a push", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })));
    const manager = new PanelManager(__context() as never, log());
    await manager.open({ view: "page", path: "projects" });
    const source = __panels()[0];
    if (source === undefined) throw new Error("expected the projects tab");
    const dispose = vi.spyOn(source, "dispose");

    await messageHandler(manager)(entryFor(manager, "page:projects"), {
      kind: "open-panel",
      route: { view: "page", path: "agents" },
      activate: true,
    });

    expect(__panels()).toHaveLength(2);
    expect(dispose).not.toHaveBeenCalled();
    expect([...entriesOf(manager).keys()]).toEqual(["page:projects", "page:agents"]);
    expect(manager.activeRoute()).toEqual({ view: "page", path: "agents" });
    manager.dispose();
    vi.unstubAllGlobals();
  });

  it("hands the source tab over on a replace, with the target's key", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })));
    const manager = new PanelManager(__context() as never, log());
    await manager.open({ view: "page", path: "settings" });
    const source = __panels()[0];
    if (source === undefined) throw new Error("expected the settings tab");
    const dispose = vi.spyOn(source, "dispose");

    await messageHandler(manager)(entryFor(manager, "page:settings"), {
      kind: "open-panel",
      route: { view: "page", path: "docs" },
      activate: true,
      replace: true,
    });

    expect(dispose).toHaveBeenCalled();
    expect([...entriesOf(manager).keys()]).toEqual(["page:docs"]);
    expect(manager.activeRoute()).toEqual({ view: "page", path: "docs" });
    manager.dispose();
    vi.unstubAllGlobals();
  });

  it("keeps the deliverable when a UUID issue route becomes its key", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) =>
        new Response(
          JSON.stringify(
            String(url).endsWith("/api/workspaces")
              ? [{ id: "ws-1", slug: "moct" }]
              : { identifier: "M-1" },
          ),
          { status: 200 },
        ),
      ),
    );
    // The id lookup goes through the API, so the context needs a token.
    const context = { ...__context(), secrets: { get: () => "t" } };
    const manager = new PanelManager(context as never, log());
    await manager.open({
      view: "issue",
      issueId: "11111111-2222-4333-8444-555555555555",
      deliverable: "report.md",
      query: "tab=diff",
    });
    // The id is rewritten to the key; the version and query stay, or the tab
    // would silently fall back to the issue without its deliverable.
    expect(entriesOf(manager).size).toBe(1);
    expect(manager.activeRoute()).toEqual({
      view: "issue",
      issueId: "M-1",
      deliverable: "report.md",
      query: "tab=diff",
    });
    manager.dispose();
    vi.unstubAllGlobals();
  });

  it("reveals an already open target instead of creating a second tab", async () => {
    __resetWindowState();
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })));
    const manager = new PanelManager(__context() as never, log());
    await manager.open({ view: "page", path: "settings" });
    await manager.open({ view: "page", path: "docs" }, { activate: false });

    await messageHandler(manager)(entryFor(manager, "page:settings"), {
      kind: "open-panel",
      route: { view: "page", path: "docs" },
      activate: true,
      replace: true,
    });

    // settings and docs; the replace closed settings and revealed docs.
    expect(__panels()).toHaveLength(2);
    expect([...entriesOf(manager).keys()]).toEqual(["page:docs"]);
    expect(manager.activeRoute()).toEqual({ view: "page", path: "docs" });
    manager.dispose();
    vi.unstubAllGlobals();
  });
});
