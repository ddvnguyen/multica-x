import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import { parseWithFallback } from "../api/schema";
import { threadKeys } from "./queries";
import { MmxThreadSchema, type MmxThread } from "./schema";
import { useWorkspaceId } from "../hooks";

/** Update which individual agents/roles an owner/admin may trigger. */
export function useUpdateThreadPolicy() {
  const qc = useQueryClient();
  const wsId = useWorkspaceId();
  return useMutation({
    mutationFn: async (input: { threadId: string; allowedAgentIds: string[] }): Promise<MmxThread> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(wsId)}/mmx/threads/${encodeURIComponent(input.threadId)}/policy`,
        {
          method: "PUT",
          body: JSON.stringify({ allowed_agent_ids: input.allowedAgentIds }),
        },
      );
      const parsed = parseWithFallback<MmxThread | null>(raw, MmxThreadSchema, null, {
        endpoint: "PUT /api/workspaces/:id/mmx/threads/:threadId/policy",
      });
      if (!parsed) throw new Error("Invalid thread policy response");
      return parsed;
    },
    onSettled: () => {
      void qc.invalidateQueries({ queryKey: threadKeys.all(wsId) });
    },
  });
}
