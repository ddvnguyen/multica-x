import { Info } from "@multica/ui/icons";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import type { IssueAssigneeType } from "@multica/core/types";
import { useQuery } from "@tanstack/react-query";
import { useWorkspaceId } from "@multica/core/hooks";
import { cn } from "@multica/ui/lib/utils";
import { modelTiersOptions } from "@multica/core/workspace/queries";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { runtimeDisplayLabel } from "@multica/core/runtimes";
import { ActorAvatar } from "../../../common/actor-avatar";
import { useT } from "../../../i18n";

/**
 * Assignee picker trigger content (M-1284). When `collapsible`, the content
 * is a size container: a wide column renders the `#tier` badge, a narrow one
 * an (i) icon whose tooltip names Tier, Runtime and Model. A size container has
 * no intrinsic width, so only a trigger that stretches to its column may use it;
 * content-sized triggers (pills) must not, or the avatar and name collapse.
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
  collapsible,
}: {
  collapsible: boolean;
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
    <span
      className={cn("flex min-w-0 max-w-full items-center gap-1.5", collapsible && "@container/assignee flex-1")}
    >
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
      <span className="min-w-0 truncate">{triggerLabel}</span>
      {showTierTag && (
        <InlineTierTag
          collapsible={collapsible}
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
  collapsible,
  tierId,
  tierName,
  modelOverride,
  runtimeId,
}: {
  collapsible: boolean;
  tierId?: string | null;
  tierName?: string | null;
  modelOverride?: string | null;
  runtimeId?: string | null;
}) {
  const { t: tAgents } = useT("agents");
  const { t: tMoct } = useT("moct");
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
        className={cn(
          "shrink-0 items-center rounded-md bg-muted px-1.5 py-0.5 text-caption text-muted-foreground",
          collapsible ? "hidden @min-[12rem]/assignee:inline-flex" : "inline-flex",
        )}
      >
        {label}
      </span>
      {collapsible && <Tooltip>
        <TooltipTrigger
          render={
            <span
              data-testid="assignee-tier-info"
              aria-label={tMoct(($) => $.agents.profile_card.tier_label)}
              tabIndex={0}
              className="inline-flex shrink-0 cursor-default items-center text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring @min-[12rem]/assignee:hidden"
            >
              <Info className="size-3.5" aria-hidden />
            </span>
          }
        />
        <TooltipContent side="top" className="flex-col items-start gap-0.5">
          <span>
            {tMoct(($) => $.agents.profile_card.tier_label)}: {name || (tierId ? tierId.slice(0, 8) : "auto")}
          </span>
          <span>
            {tAgents(($) => $.profile_card.runtime_label)}: {runtimeLabel}
          </span>
          <span>
            {tAgents(($) => $.profile_card.model_label)}: {modelLabel}
          </span>
        </TooltipContent>
      </Tooltip>}
    </>
  );
}
