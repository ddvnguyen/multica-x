"use client";

import { useCallback, useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { useCurrentWorkspace } from "@multica/core/paths";

/** The run fields that decide a display-name suffix (M-660). */
export interface AgentRunNameFields {
  /** Tier name hydrated by the server at read time. */
  tier_name?: string | null;
  /** Tier id stamped on the run; its first 8 chars are the last resort. */
  tier_id?: string | null;
  /** Concrete model the run was stamped with (tier member or override). */
  model_override?: string | null;
}

/**
 * formatAgentRunName renders `{{AgentName}}[tier]` for a run (M-660), e.g.
 * `Architect Role[gemini-4-neon]`.
 *
 * The suffix prefers the server-hydrated tier name so a rename shows
 * immediately and a deleted tier still names the run by its model. A run with
 * neither a tier nor a stamped model is a plain Agent run and keeps the bare
 * name — older servers omit both fields, so they never grow a stray `[]`.
 */
export function formatAgentRunName(
  name: string,
  run: AgentRunNameFields,
  cachedTierName?: string | null,
): string {
  if (!run.tier_id && !run.model_override) return name;
  const suffix =
    run.tier_name ||
    cachedTierName ||
    run.model_override ||
    (run.tier_id ? run.tier_id.slice(0, 8) : "");
  return suffix ? `${name}[${suffix}]` : name;
}

/**
 * useAgentRunName returns the shared formatter with the workspace tier
 * catalog wired in as the cached-name fallback. The catalog query is the same
 * one TierBadge and the pickers read, so it costs no extra request.
 */
export function useAgentRunName(): (name: string, run: AgentRunNameFields) => string {
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const tiersQuery = useQuery(modelTiersOptions(wsId));
  const tiers = useMemo(
    () => (tiersQuery.isSuccess ? (tiersQuery.data ?? []) : []),
    [tiersQuery.isSuccess, tiersQuery.data],
  );
  return useCallback(
    (name: string, run: AgentRunNameFields) => {
      const cachedTierName = run.tier_id
        ? tiers.find((tier) => tier.id === run.tier_id)?.name
        : undefined;
      return formatAgentRunName(name, run, cachedTierName);
    },
    [tiers],
  );
}
