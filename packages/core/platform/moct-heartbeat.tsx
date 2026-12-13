"use client";

import { useSyncExternalStore } from "react";
import { useQuery } from "@tanstack/react-query";
import { useAuthStore } from "../auth";
import { memberListOptions } from "../workspace/queries";
import { getCurrentWsId, subscribeToCurrentSlug } from "./workspace-storage";
import { useHeartbeat } from "./heartbeat";

interface MoctHeartbeatProps {
  surface: string | undefined;
  authStore: Parameters<typeof useHeartbeat>[1];
  apiBaseUrl: string;
}

/**
 * Mounts the MOCT owner-presence heartbeat once the active workspace and the
 * caller's membership are known.
 *
 * It lives inside `QueryProvider` (unlike the other CoreProvider effects) so it
 * can read the member list: only the workspace Owner reports presence, and a
 * guest must never POST — the guest middleware answers every non-allowlisted
 * write with 403, which the guest e2e treats as a page error.
 */
export function MoctHeartbeat({ surface, authStore, apiBaseUrl }: MoctHeartbeatProps) {
  const wsId = useSyncExternalStore(subscribeToCurrentSlug, getCurrentWsId, () => null);
  const userId = useAuthStore((s) => s.user?.id ?? null);
  const { data: members } = useQuery({
    ...memberListOptions(wsId ?? ""),
    enabled: !!wsId && !!userId,
  });
  const isOwner = !!members?.some((m) => m.user_id === userId && m.role === "owner");
  useHeartbeat(surface, authStore, apiBaseUrl, isOwner);
  return null;
}
