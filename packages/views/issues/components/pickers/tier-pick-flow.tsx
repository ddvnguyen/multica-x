"use client";

import { useCallback, useMemo, useState } from "react";
import { useQueries, useQuery } from "@tanstack/react-query";
import type { ModelTier, ModelTierMember } from "@multica/core/types";
import { useWorkspaceId } from "@multica/core/hooks";
import { runtimeDisplayLabel, runtimeModelsOptions } from "@multica/core/runtimes";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { modelTierMembersOptions } from "@multica/core/workspace/queries";
import { useT } from "../../../i18n";
import { PickerItem, PickerSection } from "./property-picker";
import { buildTierPickTree, tierPickModelCount } from "./tier-pick-tree";

/**
 * Fetches the member lists and runtime names a tier flow needs. The tier list
 * response intentionally carries only profiles (M-481), so one cached member
 * query per visible tier is the established pattern (tiers-tab.tsx does the
 * same). Callers pass the already agent-filtered tiers.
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

  return { membersByTier, runtimeLabel };
}

/**
 * M-493: the shared model → runtime step flow for picking one tier.
 *
 * A tier is a profile of ordered members, and a member is a (runtime, model)
 * mapping — the harness is derived from the runtime, so it is not a choice
 * (decision `01a20be2`, M-554). The first step picks the model, the second the
 * runtime that serves it; the leaf renders the tier config (`#name` and the
 * model) so the caller only needs the tier id.
 *
 * Model rows prefer the runtime catalog's display label: Freebuff-style
 * runtimes publish opaque ids (`m-8db1ccbba6`), and an id tells nobody what
 * model they are about to run (M-660). The id remains the fallback for a
 * runtime whose catalog is unavailable.
 *
 * The component is presentational: callers supply the already agent-filtered
 * tier list, their member map, and what to do with the pick. `onAuto` renders
 * the resolver row; omit it when Auto is not a valid choice.
 */
export function TierPickFlow({
  tiers,
  membersByTier,
  runtimeLabel,
  selectedTierId,
  onPick,
  onAuto,
  autoLabel,
  selectedModelKey,
  onModelChange,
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
  /** Optional controlled model step (used when the flow is embedded in a
   *  larger picker that wants to remember where the user was). */
  selectedModelKey?: string | null;
  onModelChange?: (modelKey: string | null) => void;
}) {
  const { t } = useT("issues");
  const autoData = useTierPickData(tiers);
  const effectiveMembers = membersByTier ?? autoData.membersByTier;
  const effectiveRuntimeLabel = runtimeLabel ?? autoData.runtimeLabel;
  const tree = useMemo(
    () => buildTierPickTree(tiers, effectiveMembers, { runtimeLabel: effectiveRuntimeLabel }),
    [tiers, effectiveMembers, effectiveRuntimeLabel],
  );
  const [localModel, setLocalModel] = useState<string | null>(null);

  const model = selectedModelKey === undefined ? localModel : selectedModelKey;
  const setModel = (next: string | null) => {
    if (selectedModelKey === undefined) setLocalModel(next);
    else onModelChange?.(next);
  };

  // One catalog per runtime in the tree, so every model row can show the name
  // the runtime itself uses. Bounded by the number of runtimes, not members.
  const runtimeIds = useMemo(
    () =>
      [
        ...new Set(
          tree
            .flatMap((candidate) => candidate.harnesses.flatMap((harness) => harness.entries))
            .map((entry) => entry.runtimeId)
            .filter((id): id is string => Boolean(id)),
        ),
      ].sort(),
    [tree],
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

  const currentModel = tree.find((candidate) => candidate.key === model);
  const entries = useMemo(
    () =>
      [...(currentModel?.harnesses.flatMap((harness) => harness.entries) ?? [])].sort(
        (a, b) => a.order - b.order,
      ),
    [currentModel],
  );

  if (tree.length === 0) {
    return (
      <div className="px-3 py-4 text-center text-caption text-muted-foreground">
        {t(($) => $.pickers.tier.tier_none_hint)}
      </div>
    );
  }

  if (!currentModel) {
    return (
      <>
        <PickerSection label={t(($) => $.pickers.tier.pick_model)}>
          {onAuto && (
            <PickerItem selected={!selectedTierId} onClick={onAuto}>
              <span className="truncate">{autoLabel ?? t(($) => $.pickers.tier.tier_auto)}</span>
            </PickerItem>
          )}
          {tree.map((candidate) => {
            // A model served by exactly one runtime has nothing to choose on
            // step two, so picking it picks its single tier directly (M-683).
            const candidateEntries = candidate.harnesses.flatMap((harness) => harness.entries);
            const singleEntry = candidateEntries.length === 1 ? candidateEntries[0] : undefined;
            return (
              <PickerItem
                key={candidate.key}
                selected={singleEntry ? selectedTierId === singleEntry.tier.id : false}
                onClick={() => {
                  if (singleEntry) onPick(singleEntry.tier.id);
                  else setModel(candidate.key);
                }}
                tooltip={
                  singleEntry
                    ? singleEntry.runtimeLabel
                    : t(($) => $.pickers.tier.pick_model_count, {
                        count: tierPickModelCount(candidate),
                      })
                }
              >
                <span className="block min-w-0 flex-1 text-left">
                  <span className="block truncate text-label font-medium">
                    {modelLabel(
                      singleEntry?.runtimeId ?? candidate.harnesses[0]?.entries[0]?.runtimeId,
                      candidate.label,
                    ) ?? candidate.label}
                  </span>
                  {singleEntry && (
                    <span className="mt-0.5 block truncate text-micro text-muted-foreground">
                      {singleEntry.runtimeLabel} · {singleEntry.tierLabel}
                    </span>
                  )}
                </span>
              </PickerItem>
            );
          })}
        </PickerSection>
      </>
    );
  }

  return (
    <>
      <PickerItem selected={false} onClick={() => setModel(null)}>
        <span className="text-muted-foreground">{t(($) => $.pickers.tier.back_to_models)}</span>
      </PickerItem>
      <PickerSection label={t(($) => $.pickers.tier.pick_runtime)}>
        {entries.map((entry) => (
          <PickerItem
            key={entry.key}
            selected={selectedTierId === entry.tier.id}
            onClick={() => onPick(entry.tier.id)}
            tooltip={entry.runtimeLabel}
          >
            <span className="block min-w-0 flex-1 text-left">
              <span className="block truncate text-label font-medium">{entry.runtimeLabel}</span>
              <span className="mt-0.5 block truncate text-micro text-muted-foreground">
                {entry.tierLabel} · {modelLabel(entry.runtimeId, entry.model) ?? entry.modelLabel}
              </span>
            </span>
          </PickerItem>
        ))}
      </PickerSection>
    </>
  );
}
