import type { Agent } from "../types";
import { isRoleAgent } from "./role-type";

/**
 * Treat the additive server signal and the legacy runtime id as one invariant.
 * New servers expose `runtime_bound`; older servers only expose a non-empty
 * `runtime_id`. Requiring both available signals also fails closed if a partial
 * response ever carries contradictory data.
 */
export function isAgentRuntimeBound(
  agent: Pick<Agent, "runtime_id" | "runtime_bound">,
): boolean {
  return (
    agent.runtime_bound !== false &&
    (agent.runtime_id ?? "").trim().length > 0
  );
}

/**
 * Readiness gate for chat and picker surfaces. A Role is model-free —
 * its tier resolver stamps runtime and model per task, so an unbound Role is
 * runnable when the workspace flag is on. Plain Agents still need a runtime;
 * with the flag off, Roles are judged exactly like plain Agents.
 */
export function isAgentRunnable(
  agent: Pick<Agent, "runtime_id" | "runtime_bound" | "subtype">,
  roleTypeEnabled: boolean,
): boolean {
  return (roleTypeEnabled && isRoleAgent(agent)) || isAgentRuntimeBound(agent);
}
