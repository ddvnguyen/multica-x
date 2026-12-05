// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
// The webview bundle only exists after `vite build` (absent in CI); the
// merge under test is about the saved list, not the HTML.
vi.mock("./html", () => ({ renderWebviewHtml: () => "<html></html>" }));
import { __context, __setConfig } from "../../test/vscode";
import { OPEN_TABS_KEY, PanelManager } from "./panels";
import type { RouteDescriptor } from "../shared/protocol";

interface TestGlobalState {
  get: (key: string) => RouteDescriptor[] | undefined;
}

function savedRoutes(context: unknown): RouteDescriptor[] {
  if (typeof context !== "object" || context === null) return [];
  if (!("globalState" in context)) return [];
  const { globalState } = context as { globalState: TestGlobalState };
  return globalState.get(OPEN_TABS_KEY) ?? [];
}

function log() {
  return { appendLine: () => {} } as never;
}

describe("persist keeps hidden revived tabs", () => {
  it("revival merges into the saved list instead of replacing it", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })),
    );
    const context = __context({
      [OPEN_TABS_KEY]: [{ view: "board" }, { view: "inbox" }],
    }) as never;
    const manager = new PanelManager(context, log());
    // Only the board revives so far; inbox is still hidden (unrevived).
    const board = {
      webview: {
        set html(_value: string) {},
        asWebviewUri: (uri: unknown) => uri,
        cspSource: "",
        onDidReceiveMessage: () => ({ dispose: () => {} }),
        postMessage: () => {},
      },
      title: "",
      reveal: () => {},
      dispose: () => {},
      onDidDispose: () => ({ dispose: () => {} }),
      onDidChangeViewState: () => ({ dispose: () => {} }),
    } as never;
    await manager.revive(board, { view: "board" });
    // The live subset (board) plus the still-hidden inbox, not board alone.
    expect(savedRoutes(context).map((route) => route.view).sort()).toEqual([
      "board",
      "inbox",
    ]);
    manager.dispose();
    vi.unstubAllGlobals();
  });
});
