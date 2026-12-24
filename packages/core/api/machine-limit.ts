import { z } from "zod";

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
