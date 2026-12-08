// @vitest-environment jsdom
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { collectHostContext, detectHost, setRegisteredHost } from "./host";

type StubWindow = {
  acquireVsCodeApi?: () => Record<string, never>;
  desktopAPI?: Record<string, never>;
  parent?: unknown;
  location: { pathname: string; search: string };
};

function stubWindow(win: StubWindow, userAgent = "Mozilla/5.0"): void {
  vi.stubGlobal("window", win);
  if (win.parent === undefined) {
    // Self-parent: the page is top-level, not embedded. jsdom's window type
    // lacks our probe fields, so one named const bridges it.
    const stubbed = globalThis.window as unknown as { parent: unknown };
    stubbed.parent = globalThis.window;
  }
  vi.stubGlobal("navigator", { userAgent });
}

describe("detectHost", () => {
  beforeEach(() => {
    setRegisteredHost(null);
    vi.unstubAllGlobals();
  });

  afterEach(() => {
    setRegisteredHost(null);
    vi.unstubAllGlobals();
  });

  it("returns browser with no window", () => {
    vi.stubGlobal("window", undefined);
    expect(detectHost()).toBe("browser");
  });

  it("prefers an explicitly registered host", () => {
    setRegisteredHost("dsh");
    expect(detectHost()).toBe("dsh");
  });

  it("detects the VS Code webview", () => {
    stubWindow({
      acquireVsCodeApi: () => ({}),
      location: { pathname: "/", search: "" },
    });
    expect(detectHost()).toBe("vscode");
  });

  it("detects desktop via preload bridge", () => {
    stubWindow({
      desktopAPI: {},
      location: { pathname: "/", search: "" },
    });
    expect(detectHost()).toBe("desktop");
  });

  it("detects portal when embedded in an iframe", () => {
    stubWindow({
      parent: {},
      location: { pathname: "/", search: "" },
    });
    expect(detectHost()).toBe("portal");
  });

  it("detects code-server by path", () => {
    stubWindow({
      location: { pathname: "/code-server/ide", search: "" },
    });
    expect(detectHost()).toBe("code-server");
  });
});

describe("collectHostContext", () => {
  it("collects route and viewport", () => {
    setRegisteredHost("portal");
    const ctx = collectHostContext({ version: "0.14.1", workspace: "ws1" });
    expect(ctx.host).toBe("portal");
    expect(ctx.version).toBe("0.14.1");
    expect(ctx.workspace).toBe("ws1");
    expect(ctx.route).toBe("/");
    expect(ctx.viewport).toMatch(/^\d+x\d+$/);
    setRegisteredHost(null);
  });
});
