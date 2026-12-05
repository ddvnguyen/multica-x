// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import { WebSocketServer } from "ws";
import type { WebviewMessage } from "../shared/protocol";
import { Relay } from "./relay";

function relay(token: string | null) {
  return new Relay({
    serverUrl: () => "http://multica.test:3702",
    workspaceSlug: () => "multica",
    token: async () => token,
    log: () => {},
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("Relay shared upstream (review item 2)", () => {
  it("refuses a socket connect without a token", async () => {
    const messages: WebviewMessage[] = [];
    await relay(null).connect(
      { kind: "ws-connect", id: "a", url: "wss://multica.vscode-bridge/ws" },
      (message) => messages.push(message),
    );
    expect(messages[0]).toMatchObject({ kind: "ws-error", id: "a" });
  });

  it("hands a joiner on a connecting socket exactly one ws-open", async () => {
    const server = new WebSocketServer({ port: 0 });
    const address = server.address();
    const port = typeof address === "object" && address !== null ? address.port : 0;
    const r = new Relay({
      serverUrl: () => `http://127.0.0.1:${port}`,
      workspaceSlug: () => "multica",
      token: async () => "t",
      log: () => {},
    });
    try {
      const first: WebviewMessage[] = [];
      const second: WebviewMessage[] = [];
      // The joiner's handshake resolves this, so the test waits for the
      // event rather than a guessed duration.
      const { promise: joinerOpened, resolve: onJoinerOpened } =
        Promise.withResolvers<void>();
      await r.connect(
        { kind: "ws-connect", id: "ws-1", url: "wss://multica.vscode-bridge/ws" },
        (message) => first.push(message),
        "p1:",
      );
      // Both attaches run before the upstream opens: the joiner must not get
      // ws-open now, else the `open` fan-out below would deliver it twice.
      await r.connect(
        { kind: "ws-connect", id: "ws-1", url: "wss://multica.vscode-bridge/ws" },
        (message) => {
          second.push(message);
          if (message.kind === "ws-open") onJoinerOpened();
        },
        "p2:",
      );
      expect(second.filter((message) => message.kind === "ws-open")).toHaveLength(0);
      await joinerOpened;
      expect(first.filter((message) => message.kind === "ws-open")).toHaveLength(1);
      expect(second.filter((message) => message.kind === "ws-open")).toHaveLength(1);
    } finally {
      r.detach("p1:");
      r.detach("p2:");
      server.close();
    }
  });
});
