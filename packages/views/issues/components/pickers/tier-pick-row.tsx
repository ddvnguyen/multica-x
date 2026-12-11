"use client";

import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { useT } from "../../../i18n";
import { useWorkspaceId } from "@multica/core/hooks";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { PropertyPicker } from "./property-picker";
import { TierPickFlow } from "./tier-pick-flow";

/**
 * M-359 single-tier pick for the run an issue create will queue (null = Auto).
 * M-633: Role-only — scoped to the picked Role's `tier_role` table.
 *
 * M-852: shared by both create surfaces (the quick-create panel and the full
 * dialog), so a pinned tier looks and behaves the same wherever the reader
 * picks it. The component owns the tier queries and the popover; the owner
 * owns the selection, because only the owner knows whether that selection
 * still belongs to the assignee on screen.
 */
export function TierPickRow({
  tierId,
  tierRole,
  onPick,
  className,
}: {
  tierId: string | null;
  tierRole?: string;
  onPick: (tierId: string | null) => void;
  /** Overrides the default row padding when a host lays the row out itself. */
  className?: string;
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
    <div
      data-tier-pick-row=""
      className={className ?? "px-5 pt-1 pb-2 shrink-0"}
    >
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
