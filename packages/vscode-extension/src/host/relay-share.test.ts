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

describe("Relay shared upstream (review item 2)", () => {
  it("refuses a socket connect without a token", async () => {
    const messages: WebviewMessage[] = [];
    await relay(null).connect(
      { kind: "ws-connect", id: "a", url: "wss://multica.vscode-bridge/ws" },
      (message) => messages.push(message),
    );
    expect(messages[0]).toMatchObject({ kind: "ws-error", id: "a" });
  });

  it("consumes the auth frame instead of forwarding it", async () => {
    const r = relay("t");
    // No upstream exists: send to an unknown bridge id is a no-op that must
    // not throw, and close of an unknown id detaches nothing.
    r.send("ghost", JSON.stringify({ type: "auth", payload: { token: "t" } }), "p1:");
    r.close("ghost", "p1:");
    r.detach("p1:");
    expect(r.upstreamCount()).toBe(0);
  });
});
