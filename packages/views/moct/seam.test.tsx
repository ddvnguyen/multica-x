// @vitest-environment node
import { afterEach, describe, expect, it, vi, type Mock } from "vitest";
import { callJson } from "./seam";

/**
 * Settings > MOCT > Memory Approve failed with "CSRF validation failed"
 * because callJson sent cookie-auth writes without the X-CSRF-Token echo
 * the server requires (server/internal/middleware/auth.go). These pin the
 * echo: session-bound value preferred, token-bound fallback, absent when
 * there is no cookie to echo.
 */

function stubFetch() {
  const handler = vi.fn(async () =>
    new Response(JSON.stringify({ ok: true }), {
      status: 200,
      headers: { "content-type": "application/json" },
    }),
  );
  vi.stubGlobal("fetch", handler);
  return handler;
}
function headersOf(fetchMock: Mock): Record<string, string> {
  return (fetchMock.mock.calls[0]?.[1]?.headers ?? {}) as Record<string, string>;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("callJson CSRF echo", () => {
  it("prefers the session-bound value", async () => {
    vi.stubGlobal("document", {
      cookie: "multica_csrf=token-bound; multica_csrf_session=session-bound",
    });
    const fetchMock = stubFetch();

    await callJson("/moct/x", (body) => body, { method: "POST", body: {} });

    expect(headersOf(fetchMock)["X-CSRF-Token"]).toBe("session-bound");
  });

  it("falls back to the token-bound value", async () => {
    vi.stubGlobal("document", { cookie: "multica_csrf=token-bound" });
    const fetchMock = stubFetch();

    await callJson("/moct/x", (body) => body, { method: "POST", body: {} });

    expect(headersOf(fetchMock)["X-CSRF-Token"]).toBe("token-bound");
  });

  it("sends no CSRF header when there is no cookie to echo", async () => {
    vi.stubGlobal("document", { cookie: "" });
    const fetchMock = stubFetch();

    await callJson("/moct/x", (body) => body, { method: "POST", body: {} });

    expect(headersOf(fetchMock)["X-CSRF-Token"]).toBeUndefined();
  });
});
