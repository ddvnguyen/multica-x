// @vitest-environment node
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  MulticaApiError,
  getIssue,
  getUnreadCount,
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

  it("lists my issues with open_only, not a capped window", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    const seen: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        seen.push(url);
        if (url.endsWith("/api/workspaces")) {
          return json([{ id: "11111111-1111-1111-1111-111111111111", slug: "moct", name: "Moct" }]);
        }
        if (url.endsWith("/api/me")) return json({ id: "me-1" });
        return json({ issues: [], total: 0 });
      }),
    );
    await listMyIssues(context());
    const issues = seen.find((url) => url.includes("/api/issues?"));
    expect(issues).toContain("open_only=true");
    expect(issues).toContain("involves_user_id=me-1");
    expect(issues).not.toContain("limit=100");
  });

  it("scopes the unread badge to the workspace, falling back to the sum", async () => {
    __setConfig({ serverUrl: "http://127.0.0.1:9", workspaceSlug: "moct" });
    vi.stubGlobal(
      "fetch",
      vi.fn(async (url: string) => {
        if (url.endsWith("/api/workspaces")) {
          return json([{ id: "ws-9", slug: "moct", name: "Moct" }]);
        }
        return json([
          { workspace_id: "ws-9", count: 148 },
          { workspace_id: "other", count: 570 },
        ]);
      }),
    );
    await expect(getUnreadCount(context())).resolves.toBe(148);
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
