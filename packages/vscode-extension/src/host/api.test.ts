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
  it("calls decisions under the workspace id, not the slug", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const seen: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        seen.push(url);
        if (url.endsWith("/api/workspaces")) {
          return json([{ id: "11111111-1111-1111-1111-111111111111", slug: "moct", name: "Moct" }]);
        }
        return json({ items: [], pending_count: 0 });
      }),
    );
    await listDecisions(context());
    const decisions = seen.find((url) => url.includes("/decisions"));
    expect(decisions).toContain("/api/workspaces/11111111-1111-1111-1111-111111111111/decisions?");
    expect(decisions).not.toContain("moct");
  });

  it("resolves an unknown configured slug to a signed-in failure", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "nope" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (url.endsWith("/api/workspaces")) {
          return json([{ id: "ws-1", slug: "moct", name: "Moct" }]);
        }
        return json([]);
      }),
    );
    await expect(listDecisions(context())).rejects.toBeInstanceOf(MulticaApiError);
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
