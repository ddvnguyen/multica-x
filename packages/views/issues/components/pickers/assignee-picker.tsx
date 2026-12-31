"use client";

import { useMemo, useState } from "react";
import { Info, Lock, UserMinus } from "@multica/ui/icons";
import { Tooltip, TooltipContent, TooltipTrigger } from "@multica/ui/components/ui/tooltip";
import type { Agent, IssueAssigneeType, MemberRole, MemberWithUser, Squad, UpdateIssueRequest } from "@multica/core/types";
import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useAuthStore } from "@multica/core/auth";
import { isAgentRuntimeBound, isRoleAgent, useAgentRoleTypeEnabled } from "@multica/core/agents";
import { canAssignAgentToIssue } from "@multica/core/permissions";
import { useActorName } from "@multica/core/workspace/hooks";
import { useWorkspaceId } from "@multica/core/hooks";
import {
  memberListOptions,
  agentListOptions,
  squadListOptions,
  modelTiersOptions,
} from "@multica/core/workspace/queries";
import { useAssigneePicksStore, selectAssigneePicks, rankAssigneePicks } from "@multica/core/issues/stores/assignee-picks-store";
import { runtimeListOptions } from "@multica/core/runtimes/queries";
import { runtimeDisplayLabel } from "@multica/core/runtimes";
import { ActorAvatar } from "../../../common/actor-avatar";
import { DeferredPopup } from "../../../common/deferred-popup";
import {
  PropertyPicker,
  PickerPanel,
  PickerItem,
  PickerSection,
  PickerEmpty,
  PICKER_TRIGGER_CLASS,
} from "./property-picker";
import { useT } from "../../../i18n";
import { matchesPinyin } from "../../../editor/extensions/pinyin-match";
import { TierPickFlow } from "./tier-pick-flow";

/**
 * Legacy boolean shape kept around for callers (e.g. `use-issue-actions.ts`)
 * that haven't migrated to the new `canAssignAgentToIssue` Decision API yet.
 * Internally redirects to the canonical rule so behaviour stays in sync.
 */
export function canAssignAgent(
  agent: Agent,
  userId: string | undefined,
  memberRole: string | undefined,
): boolean {
  return canAssignAgentToIssue(agent, {
    userId: userId ?? null,
    role: toMemberRole(memberRole),
  }).allowed;
}

// Keeps "guest": the rules refuse a guest outright, while an unknown role
// would fall through to the owner and member-grant checks.
function toMemberRole(role: string | undefined): MemberRole | null {
  return role === "owner" || role === "admin" || role === "member" || role === "guest" ? role : null;
}

interface AssigneePickerProps {
  assigneeType: IssueAssigneeType | null;
  assigneeId: string | null;
  /**
   * `true` when a batch selection spans different assignees ("mixed"): no row
   * is checked, including the unassigned row. Distinct from `assigneeType` /
   * `assigneeId` both being `null`, which means every selected issue is
   * genuinely unassigned and the unassigned row should be checked.
   */
  mixed?: boolean;
  onUpdate: (updates: Partial<UpdateIssueRequest>) => void;
  trigger?: React.ReactNode;
  triggerRender?: React.ReactElement<Record<string, unknown>>;
  /** Hover tooltip naming the property; hidden while the picker is open. */
  tooltip?: React.ReactNode;
  open?: boolean;
  onOpenChange?: (v: boolean) => void;
  align?: "start" | "center" | "end";
  /**
   * M-359: when true, picking a Role advances to a tier step (Auto default
   * + enabled tiers) instead of confirming immediately; the confirm sends
   * `{assignee_type, assignee_id, tier_id?}` in one update. M-633: plain
   * Agents, members, squads and unassigned picks confirm immediately —
   * the tier step is Role-only.
   */
  tierPick?: boolean;
  /** Optional tier id bound to the currently selected Role. When present
   *  (or null for Auto), the selected tier tag renders inside the trigger
   *  next to the Agent/Role name (M-957). */
  tierId?: string | null;
  /** Optional tier name override; otherwise resolved from `tierId`. */
  tierName?: string | null;
  /** Run model override stamped on the issue's latest run (tooltip detail). */
  modelOverride?: string | null;
  /** Run runtime id stamped on the issue's latest run (tooltip detail). */
  runtimeId?: string | null;
  side?: React.ComponentProps<typeof PropertyPicker>["side"];
  /**
   * Whether a pick feeds the local ranking right away. The create-issue
   * dialog turns this off and records only the assignee it submits.
   */
  recordPicks?: boolean;
}

/**
 * Mounting the real picker subscribes to members/agents/squads
 * queries — multiplied per board card / list row that cost froze tab
 * switches. Uncontrolled callers that bring their own trigger content get a
 * deferred lookalike trigger instead; the picker mounts on first interaction.
 * The default trigger needs `getActorName` (a members/agents subscription
 * itself), so trigger-less callers stay eager.
 */
export function AssigneePicker(props: AssigneePickerProps) {
  const hasDeferredTriggerContent =
    props.trigger !== undefined || props.triggerRender?.props.children != null;
  const canDefer =
    props.open === undefined &&
    props.onOpenChange === undefined &&
    hasDeferredTriggerContent;
  if (!canDefer) {
    return <AssigneePickerImpl {...props} />;
  }
  return (
    <DeferredPopup
      trigger={props.trigger}
      triggerRender={props.triggerRender}
      triggerClassName={PICKER_TRIGGER_CLASS}
      tooltip={props.tooltip}
    >
      {(open, onOpenChange) => (
        <AssigneePickerImpl {...props} open={open} onOpenChange={onOpenChange} />
      )}
    </DeferredPopup>
  );
}

function AssigneePickerImpl({
  assigneeType,
  assigneeId,
  mixed = false,
  onUpdate,
  trigger: customTrigger,
  triggerRender,
  tooltip,
  open: controlledOpen,
  onOpenChange: controlledOnOpenChange,
  align,
  tierPick = false,
  side,
  recordPicks = true,
  tierId,
  tierName,
  modelOverride,
  runtimeId,
}: AssigneePickerProps) {
  const { t } = useT("issues");
  const [internalOpen, setInternalOpen] = useState(false);
  const open = controlledOpen ?? internalOpen;
  const setOpen = controlledOnOpenChange ?? setInternalOpen;
  const [filter, setFilter] = useState("");
  const choices = useAssigneeChoices(filter);
  const { getActorName } = useActorName();

  const triggerLabel =
    assigneeType && assigneeId
      ? getActorName(assigneeType, assigneeId)
      : t(($) => $.pickers.assignee.trigger_unassigned);

  const selectedAgent =
    assigneeType === "agent" && assigneeId
      ? choices.agents.find((a) => a.id === assigneeId)
      : undefined;
  const selectedIsRole = !!selectedAgent && isRoleAgent(selectedAgent);
  const showTierTag =
    selectedIsRole && (tierId !== undefined || tierName != null);

  return (
    <PropertyPicker
      open={open}
      onOpenChange={(v: boolean) => {
        setOpen(v);
        if (!v) setFilter("");
      }}
      width="w-64"
      align={align}
      side={side}
      searchable
      searchPlaceholder={t(($) => $.pickers.assignee.search_placeholder)}
      onSearchChange={setFilter}
      triggerRender={triggerRender}
      triggerClassName={`${PICKER_TRIGGER_CLASS} min-w-0 max-w-full`}
      tooltip={tooltip}
      trigger={
        customTrigger ? customTrigger : assigneeType && assigneeId ? (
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
        ) : (
          <span className="text-muted-foreground">{t(($) => $.pickers.assignee.trigger_unassigned)}</span>
        )
      }
    >
      <AssigneeOptions
        choices={choices}
        filter={filter}
        assigneeType={assigneeType}
        assigneeId={assigneeId}
        mixed={mixed}
        tierPick={tierPick}
        recordPicks={recordPicks}
        onPick={(updates) => {
          onUpdate(updates);
          setOpen(false);
        }}
      />
    </PropertyPicker>
  );
}

/**
 * M-957: the selected Role's tier tag, rendered INSIDE the assignee pill next
 * to the Agent name instead of a detached row under the toolbar. `tierId ===
 * null` means Auto; a tier name is resolved from the workspace catalog only
 * when the caller did not already supply one (and only when a tag renders, so
 * pickers without a tier prop add no query).
 *
 * M-1284: the trigger is a container. When the sidebar value column is wide
 * enough the `#tier` badge renders; when it is narrow the badge collapses to
 * an (i) info icon whose tooltip names the Tier, resolved Runtime and Model,
 * so the tag is never clipped mid-word.
 */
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

/**
 * The assignee picker's search box and list without the popover, for hosting
 * inside a menu. `onPicked` runs after the choice is applied so the host can
 * close itself.
 */
export function AssigneePickerPanel({
  assigneeType,
  assigneeId,
  onUpdate,
  onPicked,
}: {
  assigneeType: IssueAssigneeType | null;
  assigneeId: string | null;
  onUpdate: (updates: Partial<UpdateIssueRequest>) => void;
  onPicked: () => void;
}) {
  const { t } = useT("issues");
  const [filter, setFilter] = useState("");
  const choices = useAssigneeChoices(filter);

  return (
    <PickerPanel
      searchable
      autoFocusSearch
      searchPlaceholder={t(($) => $.pickers.assignee.search_placeholder)}
      onSearchChange={setFilter}
    >
      <AssigneeOptions
        choices={choices}
        filter={filter}
        assigneeType={assigneeType}
        assigneeId={assigneeId}
        tierPick={false}
        onPick={(updates) => {
          onUpdate(updates);
          onPicked();
        }}
      />
    </PickerPanel>
  );
}

/**
 * Records a manual pick in this device's per-user, per-workspace queue that
 * ranks the picker. Exported for the create-issue dialog, which records only
 * the assignee it finally submits.
 */
export function useRecordAssigneePick() {
  const user = useAuthStore((s) => s.user);
  const wsId = useWorkspaceId();
  const recordPick = useAssigneePicksStore((s) => s.recordPick);
  return (type: IssueAssigneeType, id: string) => {
    if (user?.id && wsId) recordPick(user.id, wsId, { type, id });
  };
}

function useAssigneeChoices(filter: string) {
  const user = useAuthStore((s) => s.user);
  const wsId = useWorkspaceId();
  const { data: members = [] } = useQuery(memberListOptions(wsId));
  const { data: agents = [] } = useQuery(agentListOptions(wsId));
  const { data: squads = [] } = useQuery(squadListOptions(wsId));
  const picks = useAssigneePicksStore(selectAssigneePicks(user?.id, wsId));
  const ranked = useMemo(() => rankAssigneePicks(picks), [picks]);

  const currentMember = members.find((m) => m.user_id === user?.id);
  const memberRole = currentMember?.role;

  const freqMap = useMemo(() => {
    const map = new Map<string, number>();
    for (const entry of ranked) map.set(`${entry.type}:${entry.id}`, entry.count);
    return map;
  }, [ranked]);

  const getFreq = (type: string, id: string) => freqMap.get(`${type}:${id}`) ?? 0;

  // Only actors this user can pick are listed: agents they may invoke that
  // have a runtime, and squads whose leader is such an agent (the server
  // checks the leader's invoke permission). Anything else would be a row
  // that can't be clicked, or a pick the server rejects.
  const role = toMemberRole(memberRole);
  const assignableAgents = agents.filter(
    (a) =>
      !a.archived_at &&
      isAgentRuntimeBound(a) &&
      canAssignAgentToIssue(a, { userId: user?.id ?? null, role }).allowed,
  );
  const assignableAgentIds = new Set(assignableAgents.map((a) => a.id));
  const assignableSquads = squads.filter(
    (s) => !s.archived_at && assignableAgentIds.has(s.leader_id),
  );

  const query = filter.trim().toLowerCase();
  const filteredMembers = members
    .filter((m) => m.name.toLowerCase().includes(query) || matchesPinyin(m.name, query))
    .sort((a, b) => getFreq("member", b.user_id) - getFreq("member", a.user_id));
  // Roles (M-499 slice 4) partition out of the agent list behind the flag.
  // Flag off = the partition is empty and filteredAgents keeps every
  // unarchived agent, exactly as today.
  const roleTypeEnabled = useAgentRoleTypeEnabled(wsId);
  const filteredRoles = roleTypeEnabled
    ? agents
        .filter((a) => isRoleAgent(a) && !a.archived_at && (a.name.toLowerCase().includes(query) || matchesPinyin(a.name, query)))
        .sort((a, b) => getFreq("agent", b.id) - getFreq("agent", a.id))
    : [];
  const filteredAgents = assignableAgents
    .filter((a) => (!roleTypeEnabled || !isRoleAgent(a)) && (a.name.toLowerCase().includes(query) || matchesPinyin(a.name, query)))
    .sort((a, b) => getFreq("agent", b.id) - getFreq("agent", a.id));
  const filteredSquads = assignableSquads
    .filter((s) => s.name.toLowerCase().includes(query) || matchesPinyin(s.name, query))
    .sort((a, b) => getFreq("squad", b.id) - getFreq("squad", a.id));
  const runnableAgentIds = new Set(
    agents
      .filter((agent) => !agent.archived_at && isAgentRuntimeBound(agent))
      .map((agent) => agent.id),
  );
  const { data: presets = [] } = useQuery({
    queryKey: ["agent-presets", wsId],
    queryFn: () => api.listAgentPresets(wsId),
    enabled: wsId !== "",
  });
  // M-633: presets pin a tier, and only Roles pick tiers. Offer only
  // presets whose agent is a Role (flag-on); plain-Agent presets stay stored
  // but are no longer offered. Flag off = empty, as before.
  const roleIds = new Set(
    agents.filter((agent) => isRoleAgent(agent)).map((agent) => agent.id),
  );
  const filteredPresets = (roleTypeEnabled ? presets : []).filter((preset) =>
    roleIds.has(preset.agent_id) &&
    (preset.name.toLowerCase().includes(query) || preset.agent_name.toLowerCase().includes(query)),
  );

  // Recent: the top 3 actors this user picked most often on this device in
  // this workspace. Entries whose actor is gone or no longer pickable —
  // member removed, agent/squad archived or hidden above — are skipped so the
  // next one moves up. Hidden while searching so Enter still picks the first
  // match.
  const recent: RecentAssignee[] = [];
  if (!query) {
    for (const entry of ranked) {
      if (recent.length >= 3) break;
      if (entry.type === "member") {
        const member = members.find((m) => m.user_id === entry.id);
        if (member) recent.push({ type: "member", member });
      } else if (entry.type === "agent") {
        const agent = assignableAgents.find((a) => a.id === entry.id);
        if (agent) recent.push({ type: "agent", agent });
      } else if (entry.type === "squad") {
        const squad = assignableSquads.find((s) => s.id === entry.id);
        if (squad) recent.push({ type: "squad", squad });
      }
    }
  }

  return {
    userId: user?.id ?? null,
    memberRole,
    agents,
    recent,
    filteredMembers,
    filteredAgents,
    filteredRoles,
    filteredSquads,
    runnableAgentIds,
    filteredPresets,
  };
}

type RecentAssignee =
  | { type: "member"; member: MemberWithUser }
  | { type: "agent"; agent: Agent }
  | { type: "squad"; squad: Squad };

function AssigneeOptions({
  choices,
  filter,
  assigneeType,
  assigneeId,
  mixed = false,
  tierPick = false,
  recordPicks = true,
  onPick,
}: {
  choices: ReturnType<typeof useAssigneeChoices>;
  filter: string;
  assigneeType: IssueAssigneeType | null;
  assigneeId: string | null;
  mixed?: boolean;
  tierPick?: boolean;
  recordPicks?: boolean;
  onPick: (updates: Partial<UpdateIssueRequest>) => void;
}) {
  const [tierAgent, setTierAgent] = useState<{ id: string; name: string } | null>(null);
  const { t } = useT("issues");
  const { t: tMoct } = useT("moct");
  const { userId, memberRole, agents, recent, filteredMembers, filteredAgents, filteredRoles, filteredSquads, filteredPresets } =
    choices;
  const recordPick = useRecordAssigneePick();

  const isSelected = (type: string, id: string) =>
    assigneeType === type && assigneeId === id;

  if (tierAgent) {
    // M-633: the tier step is Role-only. Roles scope to their tier_role
    // table — a forced tier outside it 409s. `supportedTierIds` is dead:
    // plain Agents never reach this step, and Roles ignore `tier_ids`.
    const picked = agents.find((agent) => agent.id === tierAgent.id);
    const tierRole = picked && isRoleAgent(picked) ? picked.tier_role || undefined : undefined;
    return (
      <TierStep
        agentName={tierAgent.name}
        tierRole={tierRole}
        onBack={() => setTierAgent(null)}
        onPick={(tierId) =>
          onPick({
            assignee_type: "agent",
            assignee_id: tierAgent.id,
            ...(tierId ? { tier_id: tierId } : {}),
          })
        }
      />
    );
  }
  // One click is one pick, single issue or batch. Re-picking the current
  // assignee changes nothing, so it does not count.
  const pickActor = (type: IssueAssigneeType, id: string) => {
    if (recordPicks && !isSelected(type, id)) recordPick(type, id);
    onPick({ assignee_type: type, assignee_id: id });
  };

  // Shared by Recent and the per-type groups so selection and the private
  // lock render identically wherever an actor shows up.
  const renderMember = (m: MemberWithUser) => (
    <PickerItem
      key={m.user_id}
      selected={isSelected("member", m.user_id)}
      onClick={() => pickActor("member", m.user_id)}
    >
      <ActorAvatar actorType="member" actorId={m.user_id} size="sm" />
      <span className="truncate">{m.name}</span>
    </PickerItem>
  );

  const renderAgent = (a: Agent) => (
    <PickerItem
      key={a.id}
      selected={isSelected("agent", a.id)}
      onClick={() => pickActor("agent", a.id)}
    >
      <ActorAvatar actorType="agent" actorId={a.id} size="sm" showStatusDot />
      <span className="truncate">{a.name}</span>
      {a.visibility === "private" && (
        <Lock className="ml-auto h-3 w-3 text-muted-foreground" />
      )}
    </PickerItem>
  );

  const renderSquad = (s: Squad) => (
    <PickerItem
      key={s.id}
      selected={isSelected("squad", s.id)}
      onClick={() => pickActor("squad", s.id)}
    >
      <ActorAvatar actorType="squad" actorId={s.id} size="sm" />
      <span className="truncate">{s.name}</span>
    </PickerItem>
  );

  return (
    <>
      {/* Unassigned — always the first row, search active or not. Every
          picker in the app puts the empty value there, so "clear this field"
          never moves. */}
      <PickerItem
        emptyValue
        selected={!mixed && !assigneeType && !assigneeId}
        onClick={() => onPick({ assignee_type: null, assignee_id: null })}
      >
        <UserMinus className="h-3.5 w-3.5 text-muted-foreground" />
        <span className="text-muted-foreground">{t(($) => $.pickers.assignee.trigger_unassigned)}</span>
      </PickerItem>

      {/* Recent — empty (and hidden) while searching or without history. The
          same actors still appear in their own groups below. */}
      {recent.length > 0 && (
        <PickerSection label={t(($) => $.pickers.assignee.recent_group)}>
          {recent.map((r) =>
            r.type === "member"
              ? renderMember(r.member)
              : r.type === "agent"
                ? renderAgent(r.agent)
                : renderSquad(r.squad),
          )}
        </PickerSection>
      )}

      {filteredMembers.length > 0 && (
        <PickerSection label={t(($) => $.pickers.assignee.members_group)}>
          {filteredMembers.map(renderMember)}
        </PickerSection>
      )}

      {/* Agents */}
      {filteredPresets.length > 0 && (
        <PickerSection label={t(($) => $.pickers.assignee.agents_group)}>
          {filteredPresets.map((preset) => {
            const agent = agents.find((candidate) => candidate.id === preset.agent_id && !candidate.archived_at);
            const decision = agent ? canAssignAgentToIssue(agent, {
              userId,
              role: memberRole === "owner" || memberRole === "admin" || memberRole === "member" ? memberRole : null,
            }) : null;
            const allowed = Boolean(agent && decision?.allowed && preset.tier_enabled);
            return (
              <PickerItem
                key={`preset-${preset.id}`}
                selected={assigneeType === "agent" && assigneeId === preset.agent_id}
                disabled={!allowed}
                tooltip={!preset.tier_enabled ? undefined : decision?.message}
                onClick={() => {
                  if (!allowed) return;
                  onPick({ assignee_type: "agent", assignee_id: preset.agent_id, preset_id: preset.id });
                }}
              >
                <ActorAvatar actorType="agent" actorId={preset.agent_id} size="sm" showStatusDot />
                <span className="truncate">{preset.name}</span>
              </PickerItem>
            );
          })}
        </PickerSection>
      )}

      {filteredAgents.length > 0 && (
        <PickerSection label={t(($) => $.pickers.assignee.agents_group)}>
          {filteredAgents.map((a) => {
            const decision = canAssignAgentToIssue(a, {
              userId,
              role:
                memberRole === "owner" ||
                memberRole === "admin" ||
                memberRole === "member"
                  ? memberRole
                  : null,
            });
            const runtimeBound = isAgentRuntimeBound(a);
            const allowed = decision.allowed && runtimeBound;
            return (
              <PickerItem
                key={a.id}
                selected={isSelected("agent", a.id)}
                disabled={!allowed}
                tooltip={
                  !decision.allowed
                    ? decision.message
                    : !runtimeBound
                      ? tMoct(($) => $.issues.pickers.assignee.agent_runtime_required)
                      : undefined
                }
                onClick={() => {
                  if (!allowed) return;
                  // M-633: plain Agents never pick tiers — only Roles do.
                  // Assign directly even when `tierPick` is on.
                  pickActor("agent", a.id);
                }}
              >
                <ActorAvatar actorType="agent" actorId={a.id} size="sm" showStatusDot />
                <span className={`truncate ${allowed ? "" : "text-muted-foreground"}`}>{a.name}</span>
                {a.visibility === "private" && (
                  <Lock className="ml-auto h-3 w-3 text-muted-foreground" />
                )}
              </PickerItem>
            );
          })}
        </PickerSection>
      )}

      {filteredRoles.length > 0 && (
        <PickerSection label={tMoct(($) => $.issues.pickers.assignee.roles_group)}>
          {filteredRoles.map((a) => {
            const decision = canAssignAgentToIssue(a, {
              userId,
              role:
                memberRole === "owner" ||
                memberRole === "admin" ||
                memberRole === "member"
                  ? memberRole
                  : null,
            });
            // Roles are model-free: no runtime binding to require. The
            // backend exemption (AgentReadiness, M-510) keeps flag-on Roles
            // routable; permission still gates the row.
            const allowed = decision.allowed;
            return (
              <PickerItem
                key={a.id}
                selected={isSelected("agent", a.id)}
                disabled={!allowed}
                tooltip={!decision.allowed ? decision.message : undefined}
                onClick={() => {
                  if (!allowed) return;
                  if (tierPick) {
                    setTierAgent({ id: a.id, name: a.name });
                    return;
                  }
                  onPick({
                    assignee_type: "agent",
                    assignee_id: a.id,
                  });
                }}
              >
                <ActorAvatar actorType="agent" actorId={a.id} size="sm" showStatusDot />
                <span className={`truncate ${allowed ? "" : "text-muted-foreground"}`}>{a.name}</span>
                <span className="ml-auto shrink-0 rounded-md bg-muted px-1.5 py-0.5 text-caption text-muted-foreground">
                  {tMoct(($) => $.issues.pickers.assignee.role_badge)}
                </span>
                {a.visibility === "private" && (
                  <Lock className="h-3 w-3 text-muted-foreground" />
                )}
              </PickerItem>
            );
          })}
        </PickerSection>
      )}

      {/* Squads — group ownership; assigning to a squad routes the issue to
          its leader agent on the backend. */}
      {filteredSquads.length > 0 && (
        <PickerSection label={t(($) => $.pickers.assignee.squads_group)}>
          {filteredSquads.map(renderSquad)}
        </PickerSection>
      )}

      {filteredMembers.length === 0 &&
        filteredAgents.length === 0 &&
        filteredRoles.length === 0 &&
        filteredSquads.length === 0 &&
        filter && <PickerEmpty />}
    </>
  );
}

/**
 * TierStep is the second step of the assignee picker: after a Role is
 * chosen, the sender optionally pins one tier for this run (Auto default =
 * the idx-ranked resolver). M-633 made this Role-only — plain Agents confirm
 * directly and never reach here. The list is scoped to the Role's tier_role
 * table; the unscoped list query is kept as the empty-role fallback (a Role
 * with no tier_role set reads today's unscoped list), never for Agents.
 * M-957: the list is flat — one two-line row per tier (label, then the
 * runtime icon + model that will run) — and picking a row writes the pick back
 * as one `tier_id` update. Disabled tiers stay hidden — picking one would only
 * 409 at send.
 */
function TierStep({
  agentName,
  tierRole,
  onBack,
  onPick,
}: {
  agentName: string;
  /** A Role's tier-role: scope the list to that role's tier table (M-499). */
  tierRole?: string;
  onBack: () => void;
  onPick: (tierId: string | null) => void;
}) {
  const { t: tMoct2 } = useT("moct");
  const wsId = useWorkspaceId();
  const { data: tiers = [] } = useQuery(modelTiersOptions(wsId));
  // A Role reads its own role table (one query, cached per role); a Role
  // with no tier_role set falls back to today's unscoped list. Role tiers
  // are authoritative for forced picks — the backend 409s a tier outside
  // the Role's list.
  const { data: roleTiers } = useQuery({
    ...modelTiersOptions(wsId, tierRole),
    enabled: !!tierRole,
  });

  const eligible = useMemo(() => {
    const source = tierRole ? (roleTiers ?? []) : tiers;
    return source.filter((tier) => tier.enabled && !(tier.cooldown_until && new Date(tier.cooldown_until).getTime() > Date.now()));
  }, [tiers, roleTiers, tierRole]);

  return (
    <>
      <PickerItem selected={false} onClick={onBack}>
        <span className="text-muted-foreground">← {agentName}</span>
      </PickerItem>
      <PickerSection label={tMoct2(($) => $.issues.pickers.tier.tier_group)}>
        <TierPickFlow
          tiers={eligible}
          onPick={onPick}
          onAuto={() => onPick(null)}
        />
      </PickerSection>
    </>
  );
}
