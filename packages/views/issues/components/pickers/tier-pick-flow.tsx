"use client";

import { useCallback, useMemo } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import type { ModelTier, ModelTierMember } from "@multica/core/types";
import { useWorkspaceId } from "@multica/core/hooks";
import { providerDisplayName, runtimeDisplayLabel, runtimeModelsOptions } from "@multica/core/runtimes";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { modelTierMembersOptions } from "@multica/core/workspace/queries";
import { useT } from "../../../i18n";
import { ProviderLogo } from "../../../runtimes/components/provider-logo";
import { PickerItem, PickerSection } from "./property-picker";
import { buildTierPickRows } from "./tier-pick-tree";

/**
 * Fetches the member lists and runtime metadata a tier flow needs. The tier
 * list response intentionally carries only profiles (M-481), so one cached
 * member query per visible tier is the established pattern (tiers-tab.tsx does
 * the same). Callers pass the already agent-filtered tiers.
 */
export function useTierPickData(tiers: readonly ModelTier[]) {
  const wsId = useWorkspaceId();
  const memberQueries = useQueries({
    queries: tiers.map((tier) => modelTierMembersOptions(wsId, tier.id)),
  });
  const { data: runtimes = [] } = useQuery(runtimeListOptions(wsId));

  const membersByTier = useMemo(() => {
    const map = new Map<string, ModelTierMember[]>();
    tiers.forEach((tier, index) => {
      map.set(tier.id, memberQueries[index]?.data ?? []);
    });
    return map;
  }, [tiers, memberQueries]);

  const runtimeById = useMemo(
    () => new Map(runtimes.map((runtime) => [runtime.id, runtime])),
    [runtimes],
  );
  const runtimeLabel = useCallback(
    (runtimeId: string) => {
      const runtime = runtimeById.get(runtimeId);
      return runtime ? runtimeDisplayLabel(runtime) : undefined;
    },
    [runtimeById],
  );

  return { membersByTier, runtimeLabel, runtimeById };
}

/**
 * M-957: the flat Role tier picker.
 *
 * One row per eligible tier, ordered by the Role's tier `idx`, with Auto first
 * when `onAuto` is supplied. Each row renders on two lines:
 *   Line 1: `#tier-name` (plus `+N` when several members can run it)
 *   Line 2: runtime icon + the model display name the run will actually use
 *
 * The active member is the first enabled, non-cooling member in pick order
 * (falling back to the tier's legacy columns), and its model id is resolved
 * through the runtime catalog label so opaque ids like `m-8db1ccbba6` read as
 * the model they mean (M-660). The full runtime name and tier details live in
 * the row tooltip.
 *
 * The component is presentational: callers supply the already agent-filtered
 * tier list and their member map. `onAuto` renders the resolver row; omit it
 * when Auto is not a valid choice.
 */
export function TierPickFlow({
  tiers,
  membersByTier,
  runtimeLabel,
  selectedTierId,
  onPick,
  onAuto,
  autoLabel,
}: {
  tiers: readonly ModelTier[];
  /** Override the member data (e.g. an admin view that includes disabled rows). */
  membersByTier?: ReadonlyMap<string, readonly ModelTierMember[]>;
  /** Override runtime labels; otherwise they are fetched from the workspace. */
  runtimeLabel?: (runtimeId: string) => string | undefined;
  selectedTierId?: string | null;
  onPick: (tierId: string) => void;
  /** When supplied, an "Auto (resolver picks)" row is rendered first. */
  onAuto?: () => void;
  autoLabel?: string;
}) {
  const { t: tMoct } = useT("moct");
  const autoData = useTierPickData(tiers);
  const effectiveMembers = membersByTier ?? autoData.membersByTier;
  const rows = useMemo(
    () => buildTierPickRows(tiers, effectiveMembers),
    [tiers, effectiveMembers],
  );

  // One catalog per runtime a row can run on, so the row names the model the
  // runtime itself calls it. Bounded by the number of runtimes, not tiers.
  const runtimeIds = useMemo(
    () =>
      [
        ...new Set(
          rows
            .map((row) => row.runtimeId)
            .filter((id): id is string => Boolean(id)),
        ),
      ].sort(),
    [rows],
  );
  const catalogQueries = useQueries({
    queries: runtimeIds.map((runtimeId) => runtimeModelsOptions(runtimeId)),
  });
  const modelLabel = useCallback(
    (runtimeId: string | undefined, modelId: string): string | undefined => {
      if (!runtimeId) return undefined;
      const index = runtimeIds.indexOf(runtimeId);
      const catalog = index >= 0 ? catalogQueries[index]?.data : undefined;
      return catalog?.models?.find((candidate) => candidate.id === modelId)?.label?.trim() || undefined;
    },
    [catalogQueries, runtimeIds],
  );

  if (rows.length === 0) {
    return (
      <div className="px-3 py-4 text-center text-caption text-muted-foreground">
        {tMoct(($) => $.issues.pickers.tier.tier_none_hint)}
      </div>
    );
  }

  return (
    <>
      {onAuto && (
        <PickerItem selected={!selectedTierId} onClick={onAuto}>
          <span className="truncate">{autoLabel ?? tMoct(($) => $.issues.pickers.tier.tier_auto)}</span>
        </PickerItem>
      )}
      <PickerSection label={tMoct(($) => $.issues.pickers.tier.tier_group)}>
        {rows.map((row) => {
          const runtime = row.runtimeId ? autoData.runtimeById.get(row.runtimeId) : undefined;
          const runtimeText = row.runtimeId
            ? (runtimeLabel?.(row.runtimeId) ?? autoData.runtimeLabel(row.runtimeId) ??
              (runtime ? runtimeDisplayLabel(runtime) : undefined))
            : row.provider
              ? providerDisplayName(row.provider)
              : undefined;
          const modelText = modelLabel(row.runtimeId, row.model) ?? row.model;
          const tooltip = [runtimeText, `#${row.tier.name}`, modelText]
            .filter(Boolean)
            .join(" · ");
          return (
            <PickerItem
              key={row.tier.id}
              selected={selectedTierId === row.tier.id}
              onClick={() => onPick(row.tier.id)}
              tooltip={tooltip}
            >
              <span className="block min-w-0 flex-1 text-left">
                <span className="flex min-w-0 items-center gap-1.5">
                  <span className="truncate text-label font-medium">#{row.tier.name}</span>
                  {row.activeMemberCount > 1 && (
                    <span className="shrink-0 rounded-xs bg-muted px-1 text-micro text-muted-foreground">
                      +{row.activeMemberCount - 1}
                    </span>
                  )}
                </span>
                <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-micro text-muted-foreground">
                  <ProviderLogo
                    provider={row.provider || row.tier.provider || ""}
                    runtime={runtime}
                    className="size-3.5 shrink-0"
                  />
                  <span className="truncate">{modelText || "—"}</span>
                </span>
              </span>
            </PickerItem>
          );
        })}
      </PickerSection>
    </>
  );
}
