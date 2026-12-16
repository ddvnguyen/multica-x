import { queryOptions } from "@tanstack/react-query";
import { z } from "zod";
import { getApi } from "../api";
import { parseWithFallback } from "../api/schema";

/**
 * Workspace Owner presence, read from MOCT through the Multica proxy.
 *
 * The heartbeat writer lives in `heartbeat.ts`; this is the read half. The
 * browser never addresses moct-be directly: `GET /api/workspaces/:id/moct/team/v1/presence`
 * is an allowlisted ProxyMoct route that stamps the workspace server-side.
 *
 * A failed or malformed read is `unknown`, never `offline`. MOCT only declares
 * offline after its 150s beat expiry; a transport error must not claim the
 * Owner left.
 */
export type OwnerPresenceState = "online" | "offline" | "unknown";

export interface OwnerPresenceSnapshot {
  state: OwnerPresenceState;
  /** When the current state began (RFC3339), when known. */
  since: string | null;
  /** Last owner heartbeat (RFC3339), when known. */
  lastBeatAt: string | null;
  /** Surfaces with a live beat while online. */
  surfaces: string[];
}

export const UNKNOWN_OWNER_PRESENCE: Readonly<OwnerPresenceSnapshot> = Object.freeze({
  state: "unknown",
  since: null,
  lastBeatAt: null,
  surfaces: [],
});

/** Heartbeats repeat every 60s; poll a little slower so a tab is never the cause of a flap. */
export const OWNER_PRESENCE_REFETCH_MS = 75_000;

export function ownerPresencePath(wsId: string): string {
  return `/api/workspaces/${wsId}/moct/team/v1/presence`;
}

const ownerPresenceSchema = z
  .object({
    ok: z.boolean().optional(),
    state: z.string(),
    since: z.string().nullable().optional(),
    last_beat_at: z.string().nullable().optional(),
    surfaces: z.array(z.string()).optional(),
  })
  .passthrough();

type RawOwnerPresence = z.infer<typeof ownerPresenceSchema>;

/** Parse a proxy response leniently; contract drift degrades to `unknown`. */
export function parseOwnerPresence(body: unknown): OwnerPresenceSnapshot {
  const parsed = parseWithFallback<RawOwnerPresence | null>(
    body,
    ownerPresenceSchema,
    null,
    { endpoint: "moct.getOwnerPresence" },
  );
  if (parsed === null || parsed.ok === false) return { ...UNKNOWN_OWNER_PRESENCE };

  const state: OwnerPresenceState =
    parsed.state === "online" ? "online" : parsed.state === "offline" ? "offline" : "unknown";
  return {
    state,
    since: typeof parsed.since === "string" ? parsed.since : null,
    lastBeatAt: typeof parsed.last_beat_at === "string" ? parsed.last_beat_at : null,
    surfaces: parsed.surfaces ?? [],
  };
}

export const ownerPresenceKeys = {
  all: (wsId: string) => ["workspaces", wsId, "owner-presence"] as const,
  get: (wsId: string) => [...ownerPresenceKeys.all(wsId), "get"] as const,
};

/** Server state for the rail indicators; one cache entry per workspace. */
export function ownerPresenceOptions(wsId: string) {
  return queryOptions({
    queryKey: ownerPresenceKeys.get(wsId),
    queryFn: async () => parseOwnerPresence(await getApi().request(ownerPresencePath(wsId))),
    staleTime: 30_000,
    gcTime: 5 * 60_000,
    refetchOnWindowFocus: true,
    // Default `refetchIntervalInBackground: false` pauses this while hidden.
    refetchInterval: OWNER_PRESENCE_REFETCH_MS,
  });
}
