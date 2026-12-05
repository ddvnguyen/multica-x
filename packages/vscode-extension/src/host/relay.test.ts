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

const request = {
  kind: "http" as const,
  id: "req-1",
  url: "https://multica.vscode-bridge/api/issues?limit=1",
  method: "GET",
  headers: {
    host: "multica.vscode-bridge",
    origin: "https://multica.vscode-bridge",
    "x-workspace-slug": "multica",
    accept: "application/json",
  },
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("Relay.handleHttp", () => {
  it("resolves the panel URL against the server and adds the credential", async () => {
    const fetchMock = vi.fn(async () => new Response('{"ok":true}', { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);
    const messages: WebviewMessage[] = [];

    await relay("secret-token").handleHttp(request, (message) => messages.push(message));

    const [url, init] = fetchMock.mock.calls[0] as unknown as [URL, RequestInit];
    expect(url.toString()).toBe("http://multica.test:3702/api/issues?limit=1");
    const headers = init.headers as Headers;
    expect(headers.get("authorization")).toBe("Bearer secret-token");
    expect(headers.get("cookie")).toBe("multica_auth=secret-token");
    // The panel's own origin and host are meaningless upstream and are dropped.
    expect(headers.get("host")).toBeNull();
    expect(headers.get("origin")).toBeNull();
    expect(headers.get("x-workspace-slug")).toBe("multica");
    expect(messages[0]).toMatchObject({
      kind: "http-result",
      id: "req-1",
      status: 200,
    });
  });

  it("returns the body bytes the panel turns into a Response", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("hello", { status: 201 })),
    );
    const messages: WebviewMessage[] = [];
    await relay("t").handleHttp(request, (message) => messages.push(message));
    const result = messages[0];
    expect(result?.kind).toBe("http-result");
    if (result?.kind === "http-result") {
      expect(result.body).toBeInstanceOf(ArrayBuffer);
      expect(result.status).toBe(201);
    }
  });

  it("sends no body for 204 so the panel can build a valid Response", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(null, { status: 204 })),
    );
    const messages: WebviewMessage[] = [];
    await relay("t").handleHttp(request, (message) => messages.push(message));
    expect(messages[0]).toMatchObject({ kind: "http-result", body: null });
  });

  it("refuses to send an unauthenticated request and reports why", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    const messages: WebviewMessage[] = [];

    await relay(null).handleHttp(request, (message) => messages.push(message));

    expect(fetchMock).not.toHaveBeenCalled();
    expect(messages[0]).toMatchObject({ kind: "http-error", id: "req-1" });
    const failure = messages[0];
    if (failure?.kind === "http-error") {
      expect(failure.message).toContain("not signed in");
    }
  });
});
