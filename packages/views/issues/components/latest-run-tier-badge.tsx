import type { IssueLatestRunStamp } from "@multica/core/types";
import { TierBadge } from "./tier-badge";

/**
 * M-907: the TierBadge for issue list / board / inbox rows, read from the
 * row's `latest_run` stamp. Renders nothing for plain-Agent runs (no tier on
 * the stamp) and for rows with no stamp at all — matching the badge's own
 * "renders nothing without a tier or model" rule, tightened so a stamped
 * model alone (e.g. a legacy fallback overwrite) never adds a chip to a
 * row the resolver never tiered.
 */
export function LatestRunTierBadge({ stamp }: { stamp?: IssueLatestRunStamp | null }) {
  if (!stamp || (!stamp.tier_id && !stamp.tier_name)) return null;
  return (
    <span
      data-mc="latest-run-tier-badge"
      data-tier={stamp.tier_name ?? stamp.tier_id ?? undefined}
      className="inline-flex min-w-0 shrink-0"
    >
      <TierBadge
      tierId={stamp.tier_id ?? undefined}
      tierName={stamp.tier_name ?? undefined}
      modelOverride={stamp.model_override ?? undefined}
      runtimeId={stamp.runtime_id ?? undefined}
      explicit={stamp.tier_explicit ?? undefined}
      parked={stamp.tier_parked ?? undefined}
      failoverFrom={
        stamp.failover_from
          ? {
              tierId: stamp.failover_from.tier_id,
              tierName: stamp.failover_from.tier_name,
              reason: stamp.failover_from.reason,
            }
          : undefined
      }
      />
    </span>
  );
}
