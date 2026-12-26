import { z } from "zod";

/**
 * A Thread (M-1062, Rec 4 Phase 4A) as returned by the fork endpoints:
 * `GET /api/workspaces/{id}/mmx/threads/resolve` and
 * `PUT /api/workspaces/{id}/mmx/threads/{threadId}/policy`.
 *
 * Lenient by design (AGENTS.md: parse UI-consumed JSON through Zod with
 * fallbacks): a newer backend may add fields, and `project_id` is omitted
 * for the workspace-wide thread.
 */
export const MmxThreadSchema = z.object({
  id: z.string(),
  workspace_id: z.string(),
  project_id: z.string().nullish().catch(null),
  issue_id: z.string(),
  allowed_agent_ids: z.array(z.string()).catch([]),
  can_manage: z.boolean().catch(false),
});
export type MmxThread = z.infer<typeof MmxThreadSchema>;

export const MmxThreadListSchema = z.object({
  threads: z.array(MmxThreadSchema).catch([]),
});
