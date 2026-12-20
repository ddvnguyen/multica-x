import { useContext, useEffect, useRef } from "react";
import { QueryClientContext } from "@tanstack/react-query";
import { getApi } from "../api";
import { ownerPresenceKeys, parseOwnerPresence } from "./owner-presence";
import { getCurrentWsId, subscribeToCurrentSlug } from "./workspace-storage";

const HEARTBEAT_INTERVAL_MS = 60_000;
/** Immediate beats (tab focus etc.) fire at most once per this window. */
const IMMEDIATE_BEAT_THROTTLE_MS = 5_000;
/** A hung beat must not block later beats: abort and release the guard at 10s. */
const BEAT_TIMEOUT_MS = 10_000;

function getClientId(): string {
  if (typeof crypto !== "undefined" && crypto.randomUUID) {
    return crypto.randomUUID();
  }
  // Fallback for environments without crypto.randomUUID
  return `${Date.now()}-${Math.random().toString(36).slice(2)}`;
}

interface HeartbeatDeps {
  authStore: { getState(): { user?: { id?: string } | null }; subscribe(listener: () => void): () => void };
  apiBaseUrl: string;
}

/**
 * Send the MOCT owner-presence heartbeat while `enabled`.
 *
 * `enabled` is the caller's membership verdict: only the workspace Owner has
 * presence to report, and a guest or plain member must never POST here — the
 * guest middleware refuses every non-allowlisted write with 403, which would
 * surface as a page error on shared links.
 *
 * Besides the 60s interval, an immediate beat fires when the tab regains
 * focus / becomes visible / is restored (pageshow) or the browser comes back
 * online — throttled to one per 5s — so returning to the tab flips the Owner
 * dot online right away instead of waiting out the presence-expiry window.
 * A successful beat's response seeds the owner-presence query cache, so the
 * dot updates from the beat itself rather than the next 75s poll.
 */
export function useHeartbeat(
  surface: string | undefined,
  authStore: HeartbeatDeps["authStore"],
  _apiBaseUrl: string,
  enabled = true,
): void {
  const clientIdRef = useRef<string>(getClientId());
  const inFlight = useRef(false);
  const intervalRef = useRef<ReturnType<typeof setInterval> | null>(null);
  // Null outside a QueryClientProvider (unit tests, early mount): the beat
  // still sends, it just cannot seed the presence cache.
  const queryClient = useContext(QueryClientContext);

  useEffect(() => {
    if (!surface || !enabled) return;

    let lastBeatAt = 0;

    const sendHeartbeat = async () => {
      if (inFlight.current) return;
      if (Date.now() - lastBeatAt < IMMEDIATE_BEAT_THROTTLE_MS) return;

      const wsId = getCurrentWsId();
      const userId = authStore.getState().user?.id;
      if (!wsId || !userId) return;

      lastBeatAt = Date.now();
      inFlight.current = true;
      const controller = new AbortController();
      let rejectTimeout: ((err: Error) => void) | null = null;
      const timeout = setTimeout(() => {
        controller.abort();
        rejectTimeout?.(new Error("heartbeat timed out"));
      }, BEAT_TIMEOUT_MS);
      try {
        const api = getApi();
        // Race the request against the timeout as well as aborting it, so a
        // transport that ignores the signal still releases the in-flight
        // guard and later beats are not blocked forever.
        const request = api.request(
          `/api/workspaces/${wsId}/moct/team/v1/presence/heartbeat`,
          {
            method: "POST",
            body: JSON.stringify({
              clientId: clientIdRef.current,
              surface,
            }),
            signal: controller.signal,
          },
        );
        const timedOut = new Promise<never>((_, reject) => {
          rejectTimeout = reject;
        });
        const body = await Promise.race([request, timedOut]);
        if (body !== null && typeof body === "object") {
          const snapshot = parseOwnerPresence(body);
          if (snapshot.state !== "unknown") {
            queryClient?.setQueryData(ownerPresenceKeys.get(wsId), snapshot);
          }
        }
      } catch {
        // Silently ignore heartbeat failures (including timeouts)
      } finally {
        clearTimeout(timeout);
        inFlight.current = false;
      }
    };

    const startInterval = () => {
      if (intervalRef.current !== null) return;
      intervalRef.current = setInterval(sendHeartbeat, HEARTBEAT_INTERVAL_MS);
    };

    const stopInterval = () => {
      if (intervalRef.current !== null) {
        globalThis.clearInterval(intervalRef.current);
        intervalRef.current = null;
      }
    };

    // Try to fire the first beat immediately if already authenticated in a workspace.
    const tryInitialBeat = () => {
      const userId = authStore.getState().user?.id;
      const wsId = getCurrentWsId();
      if (userId && wsId) {
        sendHeartbeat();
        startInterval();
      }
    };

    // Subscribe to auth state changes: fire first beat when user becomes authenticated.
    const unsubAuth = authStore.subscribe(() => {
      const userId = authStore.getState().user?.id;
      if (userId) tryInitialBeat();
    });

    // Subscribe to workspace slug changes: fire first beat when workspace becomes available.
    const unsubSlug = subscribeToCurrentSlug(() => {
      tryInitialBeat();
    });

    // Immediate beat when the Owner returns to the tab / network. All of
    // these can fire together (focus + visibilitychange + pageshow), hence
    // the 5s throttle inside sendHeartbeat.
    const onReturn = () => tryInitialBeat();
    const onVisibilityChange = () => {
      if (document.visibilityState === "visible") tryInitialBeat();
    };
    if (typeof window !== "undefined") {
      window.addEventListener("focus", onReturn);
      window.addEventListener("pageshow", onReturn);
      window.addEventListener("online", onReturn);
    }
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibilityChange);
    }

    tryInitialBeat();

    return () => {
      unsubAuth();
      unsubSlug();
      if (typeof window !== "undefined") {
        window.removeEventListener("focus", onReturn);
        window.removeEventListener("pageshow", onReturn);
        window.removeEventListener("online", onReturn);
      }
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      }
      stopInterval();
    };
  }, [surface, enabled, queryClient, authStore]);
}
