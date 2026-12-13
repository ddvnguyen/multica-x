import { useEffect, useRef } from "react";
import { useSyncExternalStore } from "use-sync-external-store";
import { getApi } from "../api";
import { getCurrentWsId } from "./workspace-storage";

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

export function useHeartbeat(surface: string | undefined, authStore: HeartbeatDeps["authStore"], _apiBaseUrl: string): void {
  const clientIdRef = useRef<string>(getClientId());
  const inFlight = useRef(false);
  const intervalRef = useRef<ReturnType<typeof setInterval> | null>(null);

  useEffect(() => {
    if (!surface) return;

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

    // Fire immediately then on interval
    sendHeartbeat();
    intervalRef.current = setInterval(sendHeartbeat, HEARTBEAT_INTERVAL_MS);

    return () => {
      if (intervalRef.current !== null) {
        clearInterval(intervalRef.current);
        intervalRef.current = null;
      }
    };
  }, [surface]);
}
