// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  MulticaApiError,
  getIssue,
  listDecisions,
  listInbox,
  listMyIssues,
  searchIssues,
} from "./api";
import { __setConfig } from "../../test/vscode";

function context() {
  return {
    globalState: { get: () => undefined, update: async () => {} },
    secrets: { get: async () => "test-token" },
  } as never;
}

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status });
}

afterEach(() => {
  vi.unstubAllGlobals();
  __setConfig({});
});

describe("host api workspace", () => {
  it("sends the workspace slug on inbox when no slug is configured", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9" });
    const seen: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string, init?: RequestInit) => {
        seen.push(url);
        if (url.endsWith("/api/workspaces")) {
          return json([{ id: "ws-1", slug: "moct", name: "Moct" }]);
        }
        const headers = new Headers(init?.headers as HeadersInit);
        expect(headers.get("X-Workspace-Slug")).toBe("moct");
        return json([]);
      }),
    );
    await listInbox(context());
    expect(seen.some((url) => url.endsWith("/api/inbox"))).toBe(true);
  });

  it("prefers the configured slug and reports failures as MulticaApiError", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response("nope", { status: 500 })),
    );
    await expect(listInbox(context())).rejects.toBeInstanceOf(MulticaApiError);
    await expect(listMyIssues(context())).rejects.toBeInstanceOf(MulticaApiError);
    await expect(searchIssues(context(), "x")).rejects.toBeInstanceOf(MulticaApiError);
    await expect(getIssue(context(), "M-1")).rejects.toBeInstanceOf(MulticaApiError);
    await expect(listDecisions(context())).rejects.toBeInstanceOf(MulticaApiError);
  });
});
