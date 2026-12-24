import { queryOptions } from "@tanstack/react-query";
import { api } from "../api";
import { parseWithFallback } from "../api/schema";
import { MmxThreadListSchema, MmxThreadSchema, type MmxThread } from "./schema";

export const threadKeys = {
  all: (workspaceId: string) => ["mmx-threads", workspaceId] as const,
  resolve: (workspaceId: string, projectId: string | null) =>
    [...threadKeys.all(workspaceId), "resolve", projectId] as const,
  list: (workspaceId: string) => [...threadKeys.all(workspaceId), "list"] as const,
};

/**
 * Every thread the caller can see, used to recognise a link to a thread's
 * backing issue. A server without the route (or with the flag off) answers
 * 404: the query errors and the link keeps opening the issue view.
 */
export function threadListOptions(workspaceId: string) {
  return queryOptions({
    queryKey: threadKeys.list(workspaceId),
    queryFn: async (): Promise<MmxThread[]> => {
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(workspaceId)}/mmx/threads`,
      );
      return parseWithFallback(raw, MmxThreadListSchema, { threads: [] }, {
        endpoint: "GET /api/workspaces/:id/mmx/threads",
      }).threads;
    },
    retry: false,
    staleTime: 60_000,
    enabled: Boolean(workspaceId),
  });
}

/**
 * Resolve (lazily creating server-side) the Thread for a scope:
 * `null` project = the workspace-wide thread, an id = that project's
 * thread. The returned `issue_id` mounts the shared IssueDetail.
 */
export function threadResolveOptions(workspaceId: string, projectId: string | null) {
  return queryOptions({
    queryKey: threadKeys.resolve(workspaceId, projectId),
    queryFn: async (): Promise<MmxThread> => {
      const query = projectId ? `?project_id=${encodeURIComponent(projectId)}` : "";
      const raw = await api.request(
        `/api/workspaces/${encodeURIComponent(workspaceId)}/mmx/threads/resolve${query}`,
      );
      const parsed = parseWithFallback<MmxThread | null>(raw, MmxThreadSchema, null, {
        endpoint: "GET /api/workspaces/:id/mmx/threads/resolve",
      });
      if (!parsed) throw new Error("Invalid thread response");
      return parsed;
    },
    enabled: Boolean(workspaceId),
  });
}
