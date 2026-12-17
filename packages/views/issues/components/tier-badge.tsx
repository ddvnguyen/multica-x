"use client";

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { Layers } from "@multica/ui/icons";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { runtimeModelsOptions } from "@multica/core/runtimes";
import { useCurrentWorkspace } from "@multica/core/paths";
import { Badge } from "@multica/ui/components/ui/badge";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { useT } from "../../i18n";

/**
 * TierBadge renders the M-359 run record: which workspace tier stamped a
 * task, whether the sender pinned it (explicit `@agent#tier` / picker pick)
 * or the idx-ranked resolver chose it (auto), and whether the row is parked
 * waiting on that tier's capacity.
 *
 * `tierName` and `modelOverride` are the run's read-time stamp (M-683): they
 * let the badge render before `modelTiersOptions` has loaded, and after the
 * tier has been deleted from the catalog. The catalog remains the fallback
 * for older payloads that only carry the id, and an opaque model id is
 * resolved through the runtime's catalog label when `runtimeId` is known.
 *
 * `showModel` puts the concrete model on the badge itself (used where the
 * surrounding surface has no model column); otherwise the model is named in
 * the tooltip. Renders nothing only when the run carries neither a tier nor a
 * model stamp (legacy single-runtime run).
 */
export function TierBadge({
  tierId,
  tierName,
  modelOverride,
  runtimeId,
  showModel = false,
  explicit,
  parked,
  fallback,
  unverified,
  failoverFrom,
}: {
  tierId?: string;
  /** Read-time tier name; survives a deleted tier and a cold tier catalog. */
  tierName?: string | null;
  /** Model the run was stamped with, when it differs from the tier default. */
  modelOverride?: string | null;
  /** Runtime that served the run; resolves an opaque model id to its label. */
  runtimeId?: string | null;
  /** Render the model next to the tier name on the badge itself. */
  showModel?: boolean;
  explicit?: boolean;
  parked?: boolean;
  /** M-423: stamped tier missed the required quality floor. */
  fallback?: boolean;
  /** M-423: stamped tier has no measured quality. */
  unverified?: boolean;
  /**
   * M-907: S3 failover lineage. When the stamped run is a replacement, the
   * tooltip gains a "switched from <tier>: <reason>" line. Read from the
   * latest-run stamp on list / board / inbox rows.
   */
  failoverFrom?: {
    tierId?: string | null;
    tierName?: string | null;
    reason?: string | null;
  } | null;
}) {
  const { t: tMoct } = useT("moct");
  const workspace = useCurrentWorkspace();
  const wsId = workspace?.id ?? "";
  const tiersQuery = useQuery(modelTiersOptions(wsId));
  const tiers = useMemo(
    () => (tiersQuery.isSuccess ? (tiersQuery.data ?? []) : []),
    [tiersQuery.data, tiersQuery.isSuccess],
  );
  // Cached per runtime, so a list of runs still issues one catalog request.
  const catalogQuery = useQuery(runtimeModelsOptions(runtimeId));
  const catalogLabel = catalogQuery.data?.models
    ?.find((candidate) => candidate.id === modelOverride)
    ?.label?.trim();

  const name =
    tierName?.trim() ||
    tiers.find((tier) => tier.id === tierId)?.name ||
    (tierId ? tierId.slice(0, 8) : "");
  const model = catalogLabel || modelOverride?.trim() || "";
  if (!name && !model) return null;

  const label = name || model;
  const qualityNote = fallback
    ? ` · ${tMoct(($) => $.issues.execution_log.tier_fallback_badge)}`
    : unverified
      ? ` · ${tMoct(($) => $.issues.execution_log.tier_unverified_badge)}`
      : "";
  const detail = parked
    ? tMoct(($) => $.issues.execution_log.tier_parked_detail, { name: label })
    : explicit
      ? tMoct(($) => $.issues.execution_log.tier_explicit_detail, { name: label })
      : tMoct(($) => $.issues.execution_log.tier_auto_detail, { name: label });
  const short = parked
    ? tMoct(($) => $.issues.execution_log.tier_parked_short, { name: label })
    : explicit
      ? tMoct(($) => $.issues.execution_log.tier_explicit_short, { name: label })
      : label;
  const text = showModel && model ? `${short} · ${model}` : short;
  const failoverName = failoverFrom?.tierName?.trim() || failoverFrom?.tierId?.slice(0, 8) || "";
  const failoverReason = failoverFrom?.reason?.trim() || "";
  const failoverLine =
    failoverName || failoverReason
      ? tMoct(($) => $.issues.execution_log.tier_failover_detail, {
          name: failoverName,
          reason: failoverReason,
        })
      : "";
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Badge variant={parked ? "secondary" : "outline"} className="max-w-full gap-1">
            <Layers className="size-3 shrink-0" aria-hidden />
            <span className="truncate">{text}</span>
          </Badge>
        }
      />
      <TooltipContent>
        {detail}
        {model ? ` · ${model}` : ""}
        {qualityNote}
        {failoverLine ? ` · ${failoverLine}` : ""}
      </TooltipContent>
    </Tooltip>
  );
}
