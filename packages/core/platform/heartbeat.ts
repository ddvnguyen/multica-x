import { useEffect, useRef } from "react";
import { getApi } from "../api";
import { getCurrentWsId, subscribeToCurrentSlug } from "./workspace-storage";

const HEARTBEAT_INTERVAL_MS = 60_000;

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

  useEffect(() => {
    if (!surface || !enabled) return;

    const sendHeartbeat = async () => {
      if (inFlight.current) return;

      const wsId = getCurrentWsId();
      const userId = authStore.getState().user?.id;
      if (!wsId || !userId) return;

      inFlight.current = true;
      try {
        const api = getApi();
        await api.request(
          `/api/workspaces/${wsId}/moct/team/v1/presence/heartbeat`,
          {
            method: "POST",
            body: JSON.stringify({
              clientId: clientIdRef.current,
              surface,
            }),
          }
        );
      } catch {
        // Silently ignore heartbeat failures
      } finally {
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

    tryInitialBeat();

    return () => {
      unsubAuth();
      unsubSlug();
      stopInterval();
    };
  }, [surface, enabled]);
}
