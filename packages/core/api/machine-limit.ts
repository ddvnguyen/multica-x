import { z } from "zod";
import type { ApiClient } from "./client";
import { parseWithFallback } from "./schema";

/**
 * Machine-wide concurrency limit for a runtime's owner + machine + runtime key
 * (M-1135 S2). `supported` is false for runtimes without a local machine
 * identity (for example cloud runtimes), where no machine limit applies.
 */
export const MachineRuntimeLimitSchema = z
  .object({
    runtime_key: z.string().catch(""),
    daemon_id: z.string().catch(""),
    max_concurrent: z.number().int().nullable().catch(null),
    shared: z.boolean().catch(false),
    workspaces: z.number().int().catch(0),
    supported: z.boolean().catch(false),
  })
  .loose();

export type MachineRuntimeLimit = z.infer<typeof MachineRuntimeLimitSchema>;

export const EMPTY_MACHINE_RUNTIME_LIMIT: MachineRuntimeLimit = {
  runtime_key: "",
  daemon_id: "",
  max_concurrent: null,
  shared: false,
  workspaces: 0,
  supported: false,
};

type RequestClient = Pick<ApiClient, "request">;

export async function getMachineRuntimeLimit(
  client: RequestClient,
  runtimeId: string,
): Promise<MachineRuntimeLimit> {
  const raw = await client.request(`/api/runtimes/${runtimeId}/machine-limit`);
  return parseWithFallback<MachineRuntimeLimit>(
    raw,
    MachineRuntimeLimitSchema,
    EMPTY_MACHINE_RUNTIME_LIMIT,
    { endpoint: "GET /api/runtimes/:id/machine-limit" },
  );
}

export async function updateMachineRuntimeLimit(
  client: RequestClient,
  runtimeId: string,
  maxConcurrent: number | null,
): Promise<MachineRuntimeLimit> {
  const raw = await client.request(`/api/runtimes/${runtimeId}/machine-limit`, {
    method: "PATCH",
    body: JSON.stringify({ max_concurrent: maxConcurrent }),
  });
  return parseWithFallback<MachineRuntimeLimit>(
    raw,
    MachineRuntimeLimitSchema,
    EMPTY_MACHINE_RUNTIME_LIMIT,
    { endpoint: "PATCH /api/runtimes/:id/machine-limit" },
  );
}
