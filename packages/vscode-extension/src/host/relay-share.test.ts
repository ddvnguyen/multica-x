// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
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

describe("Relay shared sockets", () => {
  it("refuses a socket connect without a token", async () => {
    const messages: WebviewMessage[] = [];
    await relay(null).connect(
      { kind: "ws-connect", id: "a", url: "wss://multica.vscode-bridge/ws" },
      (message) => messages.push(message),
    );
    expect(messages[0]).toMatchObject({ kind: "ws-error", id: "a" });
  });
});
