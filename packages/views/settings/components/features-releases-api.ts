import { queryOptions, useMutation, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { api, parseWithFallback } from "@multica/core/api";
import { configStore } from "@multica/core/config";

export const MmxFlagStateSchema = z.object({
  key: z.string(),
  name: z.string(),
  description: z.string(),
  env_var: z.string(),
  default_enabled: z.boolean(),
  frontend_public: z.boolean(),
  env_kill_switch: z.boolean(),
  db_override: z.boolean().nullable(),
  effective_enabled: z.boolean(),
  source: z.string(),
  updated_by: z.string().optional(),
  updated_at: z.string().optional(),
});

export type MmxFlagState = z.infer<typeof MmxFlagStateSchema>;

export const MmxFeatureFlagsResponseSchema = z.object({
  flags: z.array(MmxFlagStateSchema),
  can_edit: z.boolean(),
});

export type MmxFeatureFlagsResponse = z.infer<typeof MmxFeatureFlagsResponseSchema>;

export const MmxEnvHealthSchema = z.object({
  label: z.string(),
  configured: z.boolean(),
  reachable: z.boolean(),
  url: z.string().optional(),
  version: z.string().optional(),
  commit: z.string().optional(),
  error: z.string().optional(),
});

export type MmxEnvHealth = z.infer<typeof MmxEnvHealthSchema>;

export const MmxReleaseStatusResponseSchema = z.object({
  current_env: z.string(),
  version: z.string(),
  commit: z.string(),
  started_at: z.string(),
  targets: z.array(MmxEnvHealthSchema),
});

export type MmxReleaseStatusResponse = z.infer<typeof MmxReleaseStatusResponseSchema>;

export const MmxReleaseQueueItemSchema = z.object({
  id: z.string(),
  identifier: z.string(),
  title: z.string(),
  priority: z.string(),
  updated_at: z.string(),
  release_note: z.string(),
});

export type MmxReleaseQueueItem = z.infer<typeof MmxReleaseQueueItemSchema>;

export const MmxReleaseQueueResponseSchema = z.object({
  items: z.array(MmxReleaseQueueItemSchema),
});

export type MmxReleaseQueueResponse = z.infer<typeof MmxReleaseQueueResponseSchema>;

export const mmxFeaturesReleasesKeys = {
  all: (wsId: string) => ["mmx-features-releases", wsId] as const,
  flags: (wsId: string) => [...mmxFeaturesReleasesKeys.all(wsId), "flags"] as const,
  status: (wsId: string) => [...mmxFeaturesReleasesKeys.all(wsId), "status"] as const,
  queue: (wsId: string) => [...mmxFeaturesReleasesKeys.all(wsId), "queue"] as const,
};

const EMPTY_FLAGS: MmxFeatureFlagsResponse = { flags: [], can_edit: false };
const EMPTY_QUEUE: MmxReleaseQueueResponse = { items: [] };

export function mmxFeatureFlagsOptions(wsId: string) {
  return queryOptions({
    queryKey: mmxFeaturesReleasesKeys.flags(wsId),
    queryFn: async (): Promise<MmxFeatureFlagsResponse> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(wsId)}/mmx/feature-flags`,
      );
      return parseWithFallback(raw, MmxFeatureFlagsResponseSchema, EMPTY_FLAGS, {
        endpoint: "GET /api/workspaces/:id/mmx/feature-flags",
      });
    },
    enabled: Boolean(wsId),
    retry: false,
  });
}

export function mmxReleaseStatusOptions(wsId: string) {
  return queryOptions({
    queryKey: mmxFeaturesReleasesKeys.status(wsId),
    queryFn: async (): Promise<MmxReleaseStatusResponse | null> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(wsId)}/mmx/releases/status`,
      );
      return parseWithFallback<MmxReleaseStatusResponse | null>(
        raw,
        MmxReleaseStatusResponseSchema,
        null,
        { endpoint: "GET /api/workspaces/:id/mmx/releases/status" },
      );
    },
    enabled: Boolean(wsId),
    retry: false,
  });
}

export function mmxReleaseQueueOptions(wsId: string) {
  return queryOptions({
    queryKey: mmxFeaturesReleasesKeys.queue(wsId),
    queryFn: async (): Promise<MmxReleaseQueueResponse> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(wsId)}/mmx/releases/queue`,
      );
      return parseWithFallback(raw, MmxReleaseQueueResponseSchema, EMPTY_QUEUE, {
        endpoint: "GET /api/workspaces/:id/mmx/releases/queue",
      });
    },
    enabled: Boolean(wsId),
    retry: false,
  });
}

export interface UpdateMmxFeatureFlagVariables {
  key: string;
  enabled: boolean | null;
}

export function useUpdateMmxFeatureFlagMutation(wsId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ key, enabled }: UpdateMmxFeatureFlagVariables): Promise<MmxFlagState> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(wsId)}/mmx/feature-flags/${encodeURIComponent(key)}`,
        {
          method: "PUT",
          body: JSON.stringify({ enabled }),
        },
      );
      const parsed = parseWithFallback<MmxFlagState | null>(raw, MmxFlagStateSchema, null, {
        endpoint: "PUT /api/workspaces/:id/mmx/feature-flags/:key",
      });
      if (!parsed) {
        throw new Error("Invalid feature flag response");
      }
      return parsed;
    },
    onSuccess: (updated) => {
      queryClient.setQueryData<MmxFeatureFlagsResponse>(
        mmxFeaturesReleasesKeys.flags(wsId),
        (prev) => {
          if (!prev) return prev;
          return {
            ...prev,
            flags: prev.flags.map((f) => (f.key === updated.key ? updated : f)),
          };
        },
      );
      if (updated.frontend_public) {
        configStore.getState().setFeatureFlag(updated.key, updated.effective_enabled);
      }
    },
  });
}
