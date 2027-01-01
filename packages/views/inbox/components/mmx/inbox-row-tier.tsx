import { Info } from "@multica/ui/icons";
import type { IssueLatestRunStamp } from "@multica/core/types";
import { LatestRunTierBadge } from "../../../issues/components/latest-run-tier-badge";
import { useT } from "../../../i18n";

/**
 * The tier of a sidebar Inbox row's latest run (M-1284). A compact row is one
 * narrow line, so it collapses to an (i) icon that names the tier (Owner
 * decision); a two-line row has room for the badge.
 */
export function InboxRowTier({ stamp, compact }: { stamp?: IssueLatestRunStamp | null; compact: boolean }) {
  const { t } = useT("agents");
  if (!stamp || (!stamp.tier_id && !stamp.tier_name)) return null;
  if (!compact) return <LatestRunTierBadge stamp={stamp} />;
  const label = `${t(($) => $.profile_card.tier_label)}: ${stamp.tier_name || stamp.tier_id?.slice(0, 8)}`;
  return (
    <span data-mc="inbox-row-tier-info" title={label} className="flex shrink-0 items-center text-muted-foreground">
      <Info aria-hidden className="size-3.5" />
      <span className="sr-only">, {label}</span>
    </span>
  );
}
