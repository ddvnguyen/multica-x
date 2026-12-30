import { describe, expect, it, vi } from "vitest";
import { createExternalWriterDelegate } from "../src/external-writer";
import type { MulticaProxySettings } from "../src/proxy";

const SETTINGS: MulticaProxySettings = {
  serverUrl: "https://multica.example.com/",
  token: "pat-secret",
  workspaceSlug: "moct",
  workspaceFolder: "",
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("createExternalWriterDelegate", () => {
  it("returns unclaimed when no running steerable task owns the session", async () => {
    const fetchFn = vi.fn(async (url: string) =>
      url.endsWith("/api/workspaces")
        ? jsonResponse([{ slug: "moct" }])
        : jsonResponse([
            {
              id: "t-1",
              issue_id: "i-1",
              status: "completed",
              session_id: "sess-1",
              supplement_capability: "task-supplement-v1",
              can_supplement: true,
            },
            {
              id: "t-2",
              issue_id: "i-2",
              status: "running",
              session_id: "sess-1",
              supplement_capability: null,
              can_supplement: true,
            },
          ]),
    );
    const delegate = createExternalWriterDelegate(SETTINGS, fetchFn as unknown as typeof fetch);

    const res = await delegate({
      sessionId: "sess-1",
      requestId: "req-1",
      mode: "steer",
      content: [{ type: "text", text: "hi" }],
    });
    expect(res).toEqual({ status: "unclaimed" });
    // Snapshot in the configured slug, then the readable workspace list that
    // the fallback probe consults (S4).
    expect(fetchFn).toHaveBeenCalledTimes(2);
  });

  it("returns unclaimed when two running tasks clash on the same session", async () => {
    const fetchFn = vi.fn(async () =>
      jsonResponse([
        {
          id: "t-1",
          issue_id: "i-1",
          status: "running",
          session_id: "sess-1",
          supplement_capability: "task-supplement-v1",
          can_supplement: true,
        },
        {
          id: "t-2",
          issue_id: "i-2",
          status: "running",
          session_id: "sess-1",
          supplement_capability: "task-supplement-v1",
          can_supplement: true,
        },
      ]),
    );
    const delegate = createExternalWriterDelegate(SETTINGS, fetchFn as unknown as typeof fetch);

    const res = await delegate({
      sessionId: "sess-1",
      requestId: "req-1",
      mode: "queue",
      content: [{ type: "text", text: "hi" }],
    });
    expect(res).toEqual({ status: "unclaimed" });
  });

  it("forwards steer/queue prompt to supplements API and returns accepted on 2xx", async () => {
    const fetchFn = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse([
          {
            id: "t-1",
            issue_id: "i-1",
            status: "running",
            session_id: "sess-1",
            supplement_capability: "task-supplement-v1",
            can_supplement: true,
          },
        ]),
      )
      .mockResolvedValueOnce(jsonResponse({ id: "comment-1" }, 201));

    const delegate = createExternalWriterDelegate(SETTINGS, fetchFn as unknown as typeof fetch);
    const res = await delegate({
      sessionId: "sess-1",
      requestId: "req-42",
      mode: "steer",
      content: [{ type: "text", text: "focus on tests" }],
    });

    expect(res).toEqual({ status: "accepted" });
    expect(fetchFn).toHaveBeenNthCalledWith(
      2,
      "https://multica.example.com/api/issues/i-1/tasks/t-1/supplements",
      expect.objectContaining({
        method: "POST",
        headers: {
          Authorization: "Bearer pat-secret",
          "X-Workspace-Slug": "moct",
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          content: "focus on tests",
          mode: "steer",
          client_request_id: "req-42",
        }),
      }),
    );
  });

  it("probes readable workspace slugs when the configured slug has no match (S4)", async () => {
    const requests: { url: string; slug?: string; method?: string }[] = [];
    const fetchFn = vi.fn(async (url: string, init?: RequestInit) => {
      const headers = (init?.headers ?? {}) as Record<string, string>;
      requests.push({ url, slug: headers["X-Workspace-Slug"], method: init?.method });
      if (url.endsWith("/api/workspaces")) {
        return jsonResponse([
          { slug: "moct" },
          { slug: "hydrainfer" },
          { slug: "insights" },
        ]);
      }
      if (url.endsWith("/api/agent-task-snapshot")) {
        if (headers["X-Workspace-Slug"] === "hydrainfer") {
          return jsonResponse([
            {
              id: "t-9",
              issue_id: "i-9",
              status: "running",
              session_id: "sess-9",
              supplement_capability: "task-supplement-v1",
              can_supplement: true,
            },
          ]);
        }
        return jsonResponse([]);
      }
      if (url.endsWith("/supplements")) return jsonResponse({ id: "c-1" }, 201);
      return jsonResponse({}, 404);
    });
    const delegate = createExternalWriterDelegate(SETTINGS, fetchFn as unknown as typeof fetch);

    const res = await delegate({
      sessionId: "sess-9",
      requestId: "req-9",
      mode: "steer",
      content: [{ type: "text", text: "focus" }],
    });

    expect(res).toEqual({ status: "accepted" });
    const post = requests.find((entry) => entry.method === "POST");
    expect(post?.url).toBe(
      "https://multica.example.com/api/issues/i-9/tasks/t-9/supplements",
    );
    expect(post?.slug).toBe("hydrainfer");
  });

  it("caches the readable workspace list briefly across probes (S4)", async () => {
    let now = 1_000;
    let listCalls = 0;
    const fetchFn = vi.fn(async (url: string) => {
      if (url.endsWith("/api/workspaces")) {
        listCalls += 1;
        return jsonResponse([{ slug: "moct" }]);
      }
      if (url.endsWith("/api/agent-task-snapshot")) {
        return jsonResponse([
          {
            id: "t-1",
            issue_id: "i-1",
            status: "running",
            session_id: "sess-1",
            supplement_capability: "task-supplement-v1",
            can_supplement: true,
          },
        ]);
      }
      return jsonResponse({ id: "c-1" }, 201);
    });
    const delegate = createExternalWriterDelegate(
      { ...SETTINGS, workspaceSlug: "" },
      fetchFn as unknown as typeof fetch,
      { workspaceCacheTtlMs: 60_000, now: () => now },
    );
    const claim = (requestId: string) => ({
      sessionId: "sess-1",
      requestId,
      mode: "queue" as const,
      content: [{ type: "text" as const, text: "next" }],
    });

    expect(await delegate(claim("r-1"))).toEqual({ status: "accepted" });
    now += 30_000;
    expect(await delegate(claim("r-2"))).toEqual({ status: "accepted" });
    expect(listCalls).toBe(1);
    now += 40_000;
    expect(await delegate(claim("r-3"))).toEqual({ status: "accepted" });
    expect(listCalls).toBe(2);
  });

  it("returns rejected with server error message when supplements API fails", async () => {
    const fetchFn = vi
      .fn()
      .mockResolvedValueOnce(
        jsonResponse([
          {
            id: "t-1",
            issue_id: "i-1",
            status: "running",
            session_id: "sess-1",
            supplement_capability: "task-supplement-v1",
            can_supplement: true,
          },
        ]),
      )
      .mockResolvedValueOnce(jsonResponse({ error: "task already finished" }, 409));

    const delegate = createExternalWriterDelegate(SETTINGS, fetchFn as unknown as typeof fetch);
    const res = await delegate({
      sessionId: "sess-1",
      requestId: "req-43",
      mode: "queue",
      content: [{ type: "text", text: "next turn" }],
    });

    expect(res).toEqual({ status: "rejected", reason: "task already finished" });
  });
});
