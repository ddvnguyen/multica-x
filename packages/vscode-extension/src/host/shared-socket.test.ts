// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import WebSocket, { WebSocketServer } from "ws";
import { SharedSocket } from "./shared-socket";
import { __setConfig } from "../../test/vscode";

function context() {
  return {
    globalState: { get: () => undefined, update: async () => {} },
    secrets: { get: async () => "test-token" },
  } as never;
}

afterEach(() => {
  vi.unstubAllGlobals();
  __setConfig({});
});

describe("SharedSocket workspace", () => {
  it("stays offline when no workspace is configured or listed", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:1" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify([]), { status: 200 })),
    );
    const socket = new SharedSocket({ getContext: context, log: () => {} });
    await socket.refresh();
    expect(socket.getStatus()).toBe("offline");
    socket.dispose();
  });

  it("connects with the workspace slug in the upgrade URL", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const server = new WebSocketServer({ port: 0 });
    const address = server.address();
    const port = typeof address === "object" && address !== null ? address.port : 0;
    __setConfig({ serverUrl: `http://127.0.0.1:${port}`, workspaceSlug: "moct" });
    const seenUrls: string[] = [];
    server.on("connection", (upstream, request) => {
      seenUrls.push(request.url ?? "");
      upstream.close();
    });
    const socket = new SharedSocket({ getContext: context, log: () => {} });
    await socket.refresh();
    await vi.waitFor(() => expect(seenUrls.length).toBe(1), {
      timeout: 5000,
      interval: 20,
    });
    expect(seenUrls.length).toBe(1);
    expect(seenUrls[0]).toContain("workspace_slug=moct");
    socket.dispose();
    server.close();
    expect(WebSocket.OPEN).toBe(1);
  });
});
