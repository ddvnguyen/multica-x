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
    const fetchFn = vi.fn(async () =>
      jsonResponse([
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
    expect(fetchFn).toHaveBeenCalledTimes(1);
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
