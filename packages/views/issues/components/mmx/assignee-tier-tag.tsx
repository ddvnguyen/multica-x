import { Info } from "@multica/ui/icons";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import type { IssueAssigneeType } from "@multica/core/types";
import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { runtimeDisplayLabel } from "@multica/core/runtimes";
import { ActorAvatar } from "../../../common/actor-avatar";
import { useT } from "../../../i18n";

/**
 * Assignee picker trigger content (M-1284). The trigger is a container:
 * when the sidebar value column is wide enough the `#tier` badge renders;
 * when it is narrow the badge collapses to an (i) info icon whose tooltip
 * names the Tier, resolved Runtime and Model, so the tag is never clipped
 * mid-word and the agent name stays legible.
 */
export function AssigneeTriggerContent({
  assigneeType,
  assigneeId,
  triggerLabel,
  showTierTag,
  selectedIsRole,
  tierId,
  tierName,
  modelOverride,
  runtimeId,
}: {
  assigneeType: IssueAssigneeType;
  assigneeId: string;
  triggerLabel: string;
  showTierTag: boolean;
  selectedIsRole: boolean;
  tierId?: string | null;
  tierName?: string | null;
  modelOverride?: string | null;
  runtimeId?: string | null;
}) {
  return (
    <span className="@container/assignee flex min-w-0 max-w-full flex-1 items-center gap-1.5">
      <ActorAvatar
        actorType={assigneeType}
        actorId={assigneeId}
        size="sm"
        enableHoverCard
        showStatusDot
        runStamp={
          selectedIsRole
            ? {
                tierId: tierId ?? undefined,
                tierName: tierName ?? undefined,
                modelOverride: modelOverride ?? undefined,
                runtimeId: runtimeId ?? undefined,
              }
            : undefined
        }
      />
      <span className="min-w-0 flex-1 truncate">{triggerLabel}</span>
      {showTierTag && (
        <InlineTierTag
          tierId={tierId}
          tierName={tierName}
          modelOverride={modelOverride}
          runtimeId={runtimeId}
        />
      )}
    </span>
  );
}

function InlineTierTag({
  tierId,
  tierName,
  modelOverride,
  runtimeId,
}: {
  tierId?: string | null;
  tierName?: string | null;
  modelOverride?: string | null;
  runtimeId?: string | null;
}) {
  const { t: tAgents } = useT("agents");
  const wsId = useWorkspaceId();
  const { data: tiers } = useQuery({
    ...modelTiersOptions(wsId),
    enabled: !!tierId,
  });
  const tier = tierId ? tiers?.find((candidate) => candidate.id === tierId) : undefined;
  const { data: runtimes = [] } = useQuery({
    ...runtimeListOptions(wsId),
    enabled: !!wsId,
  });
  const name = tierName?.trim() || tier?.name;
  const label = name ? `#${name}` : tierId ? `#${tierId.slice(0, 8)}` : "#auto";
  const effectiveRuntimeId = runtimeId || tier?.runtime_id || "";
  const runtime = effectiveRuntimeId
    ? runtimes.find((candidate) => candidate.id === effectiveRuntimeId)
    : undefined;
  const runtimeLabel =
    (runtime ? runtimeDisplayLabel(runtime) : "") ||
    effectiveRuntimeId ||
    tAgents(($) => $.profile_card.unknown_runtime);
  const modelLabel =
    modelOverride?.trim() ||
    tier?.model?.trim() ||
    tAgents(($) => $.profile_card.model_unset);
  return (
    <>
      <span
        data-testid="assignee-tier-tag"
        className="hidden shrink-0 items-center rounded-md bg-muted px-1.5 py-0.5 text-caption text-muted-foreground @min-[12rem]/assignee:inline-flex"
      >
        {label}
      </span>
      <Tooltip>
        <TooltipTrigger
          render={
            <span
              data-testid="assignee-tier-info"
              aria-label={tAgents(($) => $.profile_card.tier_label)}
              tabIndex={0}
              className="inline-flex shrink-0 cursor-default items-center text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring @min-[12rem]/assignee:hidden"
            >
              <Info className="size-3.5" aria-hidden />
            </span>
          }
        />
        <TooltipContent side="top" className="flex-col items-start gap-0.5">
          <span>
            {tAgents(($) => $.profile_card.tier_label)}: {name || (tierId ? tierId.slice(0, 8) : "auto")}
          </span>
          <span>
            {tAgents(($) => $.profile_card.runtime_label)}: {runtimeLabel}
          </span>
          <span>
            {tAgents(($) => $.profile_card.model_label)}: {modelLabel}
          </span>
        </TooltipContent>
      </Tooltip>
    </>
  );
}
