// @vitest-environment node
import { describe, expect, it, vi } from "vitest";

const mockRequest = vi.fn();
vi.mock("../api", () => ({ getApi: () => ({ request: mockRequest }) }));

import {
  OWNER_PRESENCE_REFETCH_MS,
  ownerPresenceKeys,
  ownerPresenceOptions,
  ownerPresencePath,
  parseOwnerPresence,
} from "./owner-presence";

describe("ownerPresencePath", () => {
  it("reads presence through the workspace-scoped Multica proxy", () => {
    expect(ownerPresencePath("ws-1")).toBe(
      "/api/workspaces/ws-1/moct/team/v1/presence",
    );
  });
});

describe("parseOwnerPresence", () => {
  it("parses the live MOCT shape", () => {
    expect(
      parseOwnerPresence({
        ok: true,
        state: "online",
        since: "2026-12-16T16:21:21.588Z",
        last_beat_at: "2026-12-16T16:32:33.906Z",
        surfaces: ["dsh-plugin"],
      }),
    ).toEqual({
      state: "online",
      since: "2026-12-16T16:21:21.588Z",
      lastBeatAt: "2026-12-16T16:32:33.906Z",
      surfaces: ["dsh-plugin"],
    });
  });

  it("parses an offline answer with no surfaces", () => {
    expect(
      parseOwnerPresence({ state: "offline", since: "2026-12-16T16:38:41.779Z" }).state,
    ).toBe("offline");
    expect(parseOwnerPresence({ state: "online" }).surfaces).toEqual([]);
  });

  it("degrades to unknown on failure, refusal, drift or garbage", () => {
    for (const body of [
      { ok: false, error: "moct unreachable" },
      { state: "away" },
      null,
      "not json",
      undefined,
    ]) {
      expect(parseOwnerPresence(body).state).toBe("unknown");
    }
  });
});

describe("ownerPresenceOptions", () => {
  it("keeps one workspace-scoped cache entry and polls behind the heartbeat", async () => {
    const options = ownerPresenceOptions("ws-1");
    expect(options.queryKey).toEqual(ownerPresenceKeys.get("ws-1"));
    expect(options.refetchInterval).toBe(OWNER_PRESENCE_REFETCH_MS);
    expect(OWNER_PRESENCE_REFETCH_MS).toBeGreaterThan(60_000);

    mockRequest.mockResolvedValueOnce({ state: "online", surfaces: ["web"] });
    await expect(options.queryFn!({} as never)).resolves.toMatchObject({ state: "online" });
    expect(mockRequest).toHaveBeenCalledWith(ownerPresencePath("ws-1"));
  });
});
