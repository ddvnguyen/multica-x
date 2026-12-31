import type { Agent, AgentRuntime } from "@multica/core/types";
import {
  isRoleAgent,
  useAgentRoleRoute,
  useAgentRoleTypeEnabled,
} from "@multica/core/agents";
import {
  deriveRuntimeHealth,
  runtimeDisplayLabel,
  type RuntimeHealth,
} from "@multica/core/runtimes";

/**
 * Run-context stamp passed into the agent tooltip by surfaces that know which
 * task/run the avatar belongs to (M-1284). Role agents have no static
 * runtime/model of their own — both come from the tier at enqueue time — so
 * this is what makes the tooltip show the real tier, runtime and model.
 */
export interface AgentRunStamp {
  tierId?: string | null;
  tierName?: string | null;
  modelOverride?: string | null;
  runtimeId?: string | null;
  runtimeName?: string | null;
}

export interface AgentRoleMetaInput {
  agent: Agent | undefined;
  runStamp?: AgentRunStamp | undefined;
  runtimes: AgentRuntime[];
  canOpenProfile: boolean;
  wsId: string | undefined;
  unknownRuntimeLabel: string;
  cloudRuntimeLabel: string;
}

export interface AgentRoleMeta {
  tierLabel: string;
  runtimeLabel: string;
  runtimeHealth: RuntimeHealth;
  modelValue: string;
}

/**
 * Resolve the Tier / Runtime / Model rows shown in the agent tooltip
 * (M-1284). A Role agent has no static runtime_id or model; both come from
 * the tier at enqueue time. Prefer the run stamp, then the role-route
 * snapshot (`GET /api/agents/{id}/role-route`), then the static fields.
 */
export function useAgentRoleMeta({
  agent,
  runStamp,
  runtimes,
  canOpenProfile,
  wsId,
  unknownRuntimeLabel,
  cloudRuntimeLabel,
}: AgentRoleMetaInput): AgentRoleMeta {
  const roleTypeEnabled = useAgentRoleTypeEnabled(wsId);
  const isRole = isRoleAgent(agent);
  const stampComplete = !!(
    runStamp?.tierName &&
    (runStamp?.runtimeId || runStamp?.runtimeName) &&
    runStamp?.modelOverride
  );
  const needRoleRoute =
    !!agent && canOpenProfile && roleTypeEnabled && isRole && !stampComplete;
  const { data: roleRoute } = useAgentRoleRoute(agent?.id ?? "", needRoleRoute);

  if (!agent) {
    return { tierLabel: "", runtimeLabel: "", runtimeHealth: "offline", modelValue: "" };
  }

  const routeTiers = roleRoute?.tiers ?? [];
  // A run stamped with a tier that has left the route must not borrow another
  // tier's model and runtime.
  const routeTier = runStamp?.tierId
    ? routeTiers.find((tier) => tier.tier_id === runStamp.tierId)
    : (routeTiers.find((tier) => tier.enabled) ?? routeTiers[0]);

  if (isRole) {
    const tierLabel = runStamp?.tierName?.trim() || routeTier?.name || "";
    const member =
      routeTier?.members.find((m) => m.runtime_status === "online" && m.runtime_id) ??
      routeTier?.members.find((m) => m.runtime_id);
    const stampRuntimeName = runStamp?.runtimeName?.trim() || "";
    const effectiveRuntimeId =
      runStamp?.runtimeId || member?.runtime_id || agent.runtime_id;
    const runtimeRow = canOpenProfile
      ? (runtimes.find((r) => r.id === effectiveRuntimeId) ?? null)
      : null;
    let runtimeLabel: string;
    let runtimeHealth: RuntimeHealth;
    if (stampRuntimeName) {
      runtimeLabel = stampRuntimeName;
      runtimeHealth = runtimeRow
        ? deriveRuntimeHealth(runtimeRow, Date.now())
        : "online";
    } else if (runtimeRow) {
      runtimeLabel = runtimeDisplayLabel(runtimeRow);
      runtimeHealth = deriveRuntimeHealth(runtimeRow, Date.now());
    } else if (member?.runtime_name) {
      runtimeLabel = member.runtime_name;
      runtimeHealth =
        member.runtime_status === "online"
          ? "online"
          : member.runtime_status === "unstable"
            ? "recently_lost"
            : "offline";
    } else {
      runtimeLabel = unknownRuntimeLabel;
      runtimeHealth = "offline";
    }
    const modelOverride = runStamp?.modelOverride?.trim() || "";
    return {
      tierLabel,
      runtimeLabel,
      runtimeHealth,
      modelValue: modelOverride || routeTier?.model?.trim() || "",
    };
  }

  const runtime = canOpenProfile
    ? (runtimes.find((r) => r.id === agent.runtime_id) ?? null)
    : null;
  const isCloud = agent.runtime_mode === "cloud";
  const runtimeHealth: RuntimeHealth = isCloud
    ? "online"
    : runtime
      ? deriveRuntimeHealth(runtime, Date.now())
      : agent.runtime_availability === "online"
        ? "online"
        : agent.runtime_availability === "unstable"
          ? "recently_lost"
          : "offline";
  const runtimeLabel = runtime
    ? runtimeDisplayLabel(runtime)
    : isCloud
      ? cloudRuntimeLabel
      : unknownRuntimeLabel;
  return {
    tierLabel: "",
    runtimeLabel,
    runtimeHealth,
    modelValue: agent.model,
  };
}
