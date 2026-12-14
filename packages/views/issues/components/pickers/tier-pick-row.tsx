"use client";

import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { useT } from "../../../i18n";
import { PropertyPicker } from "./property-picker";
import { TierPickFlow } from "./tier-pick-flow";

/** M-359 single-tier pick for a create/run trigger (null = Auto).
 * M-633: Role-only — scoped to the picked Role's tier_role table.
 *
 * Shared by the quick-create modal (M-359) and the full create-issue dialog
 * (M-852) so both entry points offer the same picker instead of a fork. */
export function TierPickRow({
  tierId,
  tierRole,
  onPick,
}: {
  tierId: string | null;
  tierRole?: string;
  onPick: (tierId: string | null) => void;
}) {
  const { t } = useT("modals");
  const wsId = useWorkspaceId();
  const [open, setOpen] = useState(false);
  const { data: tiers = [] } = useQuery(modelTiersOptions(wsId));
  const { data: roleTiers } = useQuery({
    ...modelTiersOptions(wsId, tierRole),
    enabled: !!tierRole,
  });
  const enabled = useMemo(() => {
    const source = tierRole ? (roleTiers ?? []) : tiers;
    return source.filter((tier) => tier.enabled);
  }, [tiers, roleTiers, tierRole]);
  if (enabled.length === 0) return null;
  const pick = (next: string | null) => {
    onPick(next);
    setOpen(false);
  };
  return (
    <div className="px-5 pt-1 pb-2 shrink-0">
      <PropertyPicker
        open={open}
        onOpenChange={setOpen}
        width="w-64"
        trigger={
          <span className="truncate">
            {tierId
              ? `#${enabled.find((tier) => tier.id === tierId)?.name ?? tierId.slice(0, 8)}`
              : t(($) => $.create_issue.tier.tier_auto_trigger)}
          </span>
        }
      >
        <TierPickFlow
          tiers={enabled}
          selectedTierId={tierId}
          onPick={pick}
          onAuto={() => pick(null)}
        />
      </PropertyPicker>
    </div>
  );
}
