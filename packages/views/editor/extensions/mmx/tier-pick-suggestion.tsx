"use client";

import { forwardRef, useEffect, useImperativeHandle, useState } from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { getCurrentWsId } from "@multica/core/platform";
import {
  agentListOptions,
  modelTierMembersOptions,
  modelTiersOptions,
  workspaceKeys,
} from "@multica/core/workspace/queries";
import {
  providerDisplayName,
  runtimeDisplayLabel,
  runtimeListOptions,
  runtimeModelDisplayName,
} from "@multica/core/runtimes";
import { AGENT_ROLE_TYPE_FLAG } from "@multica/core/feature-flags";
import { configStore, featureFlagEnabled } from "@multica/core/config";
import { useAuthStore } from "@multica/core/auth";
import { isRoleAgent } from "@multica/core/agents";
import type { Agent, MemberWithUser, ModelTierMember } from "@multica/core/types";
import { cn } from "@multica/ui/lib/utils";
import { Extension, type Editor } from "@tiptap/core";
import Suggestion, { type SuggestionOptions } from "@tiptap/suggestion";
import type { Node as ProseMirrorNode } from "@tiptap/pm/model";
import { PluginKey } from "@tiptap/pm/state";
import { ProviderLogo } from "../../../runtimes/components/provider-logo";
import { useT } from "../../../i18n";
import { isPickerAcceptKey, pickerNavigationDirection } from "../../../common/picker-keys";
import { isFutureCooldown, tierAllMembersCooling } from "../../../issues/components/pickers/tier-pick-tree";
import { createSuggestionPopupRender } from "../suggestion-popup";
import { armSuggestionTrigger, isTriggerArmedAt } from "../suggestion-trigger-arming";
import type { MentionItem, MentionListRef } from "../mention-suggestion";

/**
 * Editors whose current `#` was inserted by the `@Role` pick (M-660), not
 * typed by the user. Only that `#` may be removed when the tier picker is
 * dismissed — a `#` the user typed is their own text and stays.
 */
const autoTierTriggerEditors = new WeakSet<Editor>();

/**
 * M-633: presets pin a tier, and only Roles pick tiers. Scope the rows to
 * presets whose agent is a Role (flag-on); plain-Agent presets stay stored
 * but are no longer offered. Flag off = empty, as before.
 */
export function useRolePresetMentionItems(wsId: string, normalizedQuery: string): MentionItem[] {
  const roleTypeEnabled = featureFlagEnabled(
    configStore.getState().featureFlags,
    AGENT_ROLE_TYPE_FLAG,
  );
  const agentsQuery = useQuery({
    ...agentListOptions(wsId),
    enabled: wsId !== "" && roleTypeEnabled,
    staleTime: 60_000,
  });
  const presetsQuery = useQuery({
    queryKey: ["agent-presets", wsId],
    queryFn: () => api.listAgentPresets(wsId),
    enabled: wsId !== "" && roleTypeEnabled,
    staleTime: 60_000,
  });
  const roleIds = new Set(
    ((agentsQuery.data ?? []) as Agent[])
      .filter((agent) => isRoleAgent(agent))
      .map((agent) => agent.id),
  );
  const presetRows = presetsQuery.data ?? [];
  return (roleTypeEnabled ? presetRows : [])
    .filter((preset) => roleIds.has(preset.agent_id))
    .filter(
      (preset) =>
        !normalizedQuery ||
        preset.name.toLowerCase().includes(normalizedQuery.toLowerCase()) ||
        preset.agent_name.toLowerCase().includes(normalizedQuery.toLowerCase()),
    )
    .map((preset) => ({
      id: preset.id,
      label: preset.name,
      description: `${preset.agent_name} · ${preset.tier_name}`,
      type: "preset" as const,
    }));
}

/**
 * Remove the transient `#query` a tier pick owns, leaving a plain `@Role `
 * (M-660). Exported for tests.
 *
 * The `#` is only ever a trigger: the explicit pick lives in the mention
 * label (`name#tier`), so a `#` left behind would be posted as literal text.
 * Idempotent — a successful pick already deleted the trigger and rewrote the
 * label, so the text no longer looks like one and nothing happens. Called on
 * Auto, Esc, Space and outside clicks.
 */
export function stripTransientTierTrigger(
  editor: Editor,
  range: { from: number; to: number },
) {
  const doc = editor.state.doc;
  if (range.from < 0 || range.to > doc.content.size || range.to <= range.from) return;
  const text = doc.textBetween(range.from, range.to, "\n", "\n");
  // Not the trigger any more (a pick consumed it), or a range that now spans
  // real prose: leave the document alone.
  if (!text.startsWith("#") || /\s/.test(text)) return;
  const after = doc.textBetween(range.to, Math.min(range.to + 1, doc.content.size), "\n", "\n");
  const tr = editor.state.tr.delete(range.from, range.to);
  // Keep the word break the user's Space would have left behind, and give the
  // mention its usual trailing space when nothing follows.
  if (after !== " ") tr.insertText(" ", range.from);
  editor.view.dispatch(tr);
}

/**
 * Esc / Space / outside click on the tier picker (M-660): drop the transient
 * `#` an `@Role` pick armed. Returns true when this editor's trigger was the
 * one removed, so a `#` the user typed is never touched. Exported for tests.
 */
export function dismissAutoTierTrigger(
  editor: Editor,
  range: { from: number; to: number },
): boolean {
  if (!autoTierTriggerEditors.delete(editor)) return false;
  stripTransientTierTrigger(editor, range);
  return true;
}

/** The Role's tier key when `item` targets an Agent-Role with one. */
export function roleTierKey(qc: QueryClient, item: MentionItem): string | null {
  if (!item.isRole) return null;
  const wsId = getCurrentWsId();
  if (!wsId) return null;
  const agents = (qc.getQueryData(workspaceKeys.agents(wsId)) ?? []) as Agent[];
  return agents.find((agent) => agent.id === item.id)?.tier_role || null;
}

/** Tiptap's default insert: the mention pill followed by one space. */
export function insertPlainMention(
  editor: Editor,
  range: { from: number; to: number },
  item: MentionItem,
) {
  const nodeAfter = editor.view.state.selection.$to.nodeAfter;
  const overrideSpace = nodeAfter?.text?.startsWith(" ");
  const to = overrideSpace ? range.to + 1 : range.to;
  editor
    .chain()
    .focus()
    .insertContentAt(
      { from: range.from, to },
      [
        { type: "mention", attrs: { id: item.id, label: item.label, type: item.type } },
        { type: "text", text: " " },
      ],
    )
    .run();
  window.getSelection()?.collapseToEnd();
}

/**
 * M-660: a Role lands as `@Role#`, with the `#` armed so the existing
 * `#tier` suggestion opens immediately (same signal the block handle's
 * "+" uses, `armSuggestionTrigger`). Its tier catalog is prefetched here so
 * the list never flashes empty; `buildTierPickItems` refuses to fall back
 * to unscoped tiers until that query resolves.
 */
export function insertRoleWithTierPick(
  qc: QueryClient,
  editor: Editor,
  range: { from: number; to: number },
  item: MentionItem,
  tierRole: string,
) {
  const wsId = getCurrentWsId();
  if (wsId) void qc.prefetchQuery(modelTiersOptions(wsId, tierRole));
  editor
    .chain()
    .focus()
    .insertContentAt(range, [
      { type: "mention", attrs: { id: item.id, label: item.label, type: item.type } },
      { type: "text", text: "#" },
    ])
    .run();
  autoTierTriggerEditors.add(editor);
  // A mention is a one-position inline atom, so the `#` just inserted sits
  // at range.from + 1 — the position the tier suggestion must see armed.
  const tr = editor.state.tr;
  armSuggestionTrigger(tr, range.from + 1);
  editor.view.dispatch(tr);
}

export interface TierPickItem {
  id: string;
  name: string;
  /** Active member's harness/provider (M-660); absent on the Auto row. */
  provider?: string;
  model?: string;
  runtimeId?: string;
  disabled: boolean;
  /** Why a row cannot be picked, for the row's trailing label. */
  disabledReason?: "disabled" | "owner_only";
  /**
   * Row 0 (M-660): no explicit pick. Choosing it — like Esc or Space — drops
   * the transient `#` and leaves the plain `@Role ` mention.
   */
  isAuto?: boolean;
}

const MAX_TIER_ITEMS = 20;

/**
 * The member a run would actually use: the first enabled one in pick order
 * (M-493 position, then creation). Falls back to the first row when every
 * member is disabled, so the picker can still name the tier's configuration.
 */
export function activeTierMember(
  members: readonly ModelTierMember[] | undefined,
  now: number = Date.now(),
): ModelTierMember | undefined {
  if (!members || members.length === 0) return undefined;
  const ordered = [...members].sort(
    (a, b) =>
      a.position - b.position ||
      a.created_at.localeCompare(b.created_at) ||
      a.id.localeCompare(b.id),
  );
  const enabled = ordered.filter((member) => member.enabled !== false);
  // M-957: the member a run will actually use is the first enabled,
  // non-cooling one in pick order — not a cooling runtime that would fail over.
  return (
    enabled.find((member) => !isFutureCooldown(member.cooldown_until, now)) ??
    enabled[0] ??
    ordered[0]
  );
}

/** The signed-in user's id, or null when no auth store is registered. */
function currentUserId(): string | null {
  const readState = (
    useAuthStore as unknown as { getState?: () => { user?: { id?: string } | null } }
  ).getState;
  if (typeof readState !== "function") return null;
  return readState().user?.id ?? null;
}

/** Strict workspace owner — the server's rule for picking a manual-only tier. */
function currentMemberIsOwner(qc: QueryClient, wsId: string): boolean {
  const userId = currentUserId();
  if (!userId) return false;
  const members = (qc.getQueryData(workspaceKeys.members(wsId)) ?? []) as MemberWithUser[];
  return members.some((member) => member.user_id === userId && member.role === "owner");
}

/** Exported for tests: filters the cached workspace tiers by name. With a
 * Role key, reads that Role's tier table only — until that query resolves the
 * picker shows nothing rather than offering unscoped tiers outside the Role.
 * M-660 prepends the resolver row and names each tier by its active member's
 * runtime and model, not the legacy tier columns. */
export function buildTierPickItems(qc: QueryClient, query: string, role?: string): TierPickItem[] {
  const wsId = getCurrentWsId();
  if (!wsId) return [];
  const q = query.trim().toLowerCase();
  const readTiers = (key: readonly unknown[]) =>
    qc.getQueryData(key) as
      | Array<{
          id: string;
          name: string;
          provider?: string;
          model?: string;
          runtime_id?: string;
          enabled: boolean;
          manual_only?: boolean;
          cooldown_until?: string;
        }>
      | undefined;
  const scoped = role ? readTiers([...workspaceKeys.tiers(wsId), role]) : undefined;
  // M-647: an unloaded Role list must not fall back to the unscoped catalog.
  if (role && scoped === undefined) return [];
  const tiers = role ? (scoped ?? []) : (readTiers(workspaceKeys.tiers(wsId)) ?? []);
  const isOwner = currentMemberIsOwner(qc, wsId);
  const rows = tiers
    .filter((t) => !q || t.name.toLowerCase().includes(q))
    .filter((t) => {
      if (t.enabled === false) return false;
      if (isFutureCooldown(t.cooldown_until)) return false;
      const members = qc.getQueryData<ModelTierMember[]>(workspaceKeys.tierMembers(wsId, t.id));
      if (tierAllMembersCooling(members)) return false;
      return true;
    })
    .slice(0, MAX_TIER_ITEMS - 1)
    .map((t): TierPickItem => {
      const member = activeTierMember(
        qc.getQueryData<ModelTierMember[]>(workspaceKeys.tierMembers(wsId, t.id)),
      );
      // Manual-only tiers are owner-picks only (roleExplicitTier refuses the
      // rest at send), so a member must not be offered one as selectable.
      const ownerOnly = t.manual_only === true && !isOwner;
      return {
        id: t.id,
        name: t.name,
        // A tier with no members (older backend) still names itself through
        // its legacy columns rather than showing an empty row.
        provider: member?.provider || t.provider,
        model: member?.model || t.model,
        runtimeId: member?.runtime_id || t.runtime_id,
        disabled: !t.enabled || ownerOnly,
        ...(t.enabled && ownerOnly
          ? { disabledReason: "owner_only" as const }
          : !t.enabled
            ? { disabledReason: "disabled" as const }
            : {}),
      };
    });
  return [{ id: "auto", name: "", disabled: false, isAuto: true }, ...rows];
}

export const TierPickList = forwardRef<MentionListRef, { items: TierPickItem[]; command: (item: TierPickItem) => void }>(
  function TierPickList({ items, command }, ref) {
    const { t } = useT("moct");
    const [selected, setSelected] = useState(0);
    const wsId = getCurrentWsId() ?? "";
    const qc = useQueryClient();
    const { data: runtimes = [] } = useQuery(runtimeListOptions(wsId));
    useEffect(() => setSelected(0), [items]);
    useImperativeHandle(ref, () => ({
      onKeyDown: ({ event }) => {
        const dir = pickerNavigationDirection(event);
        if (dir === "next") {
          setSelected((s) => (s + 1) % Math.max(items.length, 1));
          return true;
        }
        if (dir === "prev") {
          setSelected((s) => (s - 1 + items.length) % Math.max(items.length, 1));
          return true;
        }
        if (isPickerAcceptKey(event)) {
          const item = items[selected];
          if (item && !item.disabled) command(item);
          return true;
        }
        return false;
      },
    }));
    if (items.length === 0) return null;

    return (
      // M-492: share the floating-menu chrome with MentionList and the slash /
      // block menus. Without an opaque `bg-popover` surface, border and shadow
      // the rows were transparent and the issue activity behind the composer
      // bled through, making the picker look stacked and duplicated. The single
      // clamped scroll container also keeps long tier lists inside the viewport.
      <div
        data-mc="editor-menu"
        data-kind="tier"
        role="listbox"
        aria-label={t(($) => $.editor.mention.tier_list_label)}
        className="w-80 max-h-[min(300px,var(--suggestion-available-height,300px))] overflow-y-auto overscroll-contain rounded-md border bg-popover py-1 shadow-surface"
      >
        {items.map((item, i) => {
          const runtime = !item.isAuto && item.runtimeId
            ? runtimes.find((candidate) => candidate.id === item.runtimeId)
            : undefined;
          const runtimeLabel = item.isAuto
            ? undefined
            : runtime
              ? runtimeDisplayLabel(runtime)
              : item.provider
                ? providerDisplayName(item.provider)
                : undefined;
          return (
            <button
              key={item.id}
              type="button"
              role="option"
              aria-selected={i === selected}
              disabled={item.disabled}
              title={runtimeLabel || undefined}
              className={cn("flex w-full items-center gap-2 px-3 py-1.5 text-left", i === selected && "bg-accent")}
              onMouseDown={(e) => {
                e.preventDefault();
                if (!item.disabled) command(item);
              }}
              onMouseEnter={() => setSelected(i)}
            >
              {item.isAuto ? (
                <span className="font-medium">{t(($) => $.editor.mention.tier_auto)}</span>
              ) : (
                <span className="block min-w-0 flex-1">
                  <span className="block truncate text-label font-medium">#{item.name}</span>
                  <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-micro text-muted-foreground">
                    <ProviderLogo
                      provider={item.provider ?? ""}
                      runtime={runtime}
                      className="size-3.5 shrink-0"
                    />
                    <span className="truncate">
                      {runtimeModelDisplayName(qc, item.runtimeId, item.model) ?? item.model ?? item.name}
                    </span>
                  </span>
                </span>
              )}
              {item.disabled ? (
                <span className="ml-auto shrink-0 text-muted-foreground">
                  {item.disabledReason === "owner_only"
                    ? t(($) => $.editor.mention.tier_owner_only)
                    : t(($) => $.editor.mention.tier_disabled)}
                </span>
              ) : null}
            </button>
          );
        })}
      </div>
    );
  },
);

/**
 * `#tier` picker (M-359), M-633 Role-only: after an `@Role` mention pill,
 * typing `#` lists that Role's tier table. Selecting one rewrites the
 * PRECEDING Role mention node's label to `name#tier`, which serializes to
 * `[@name#tier](mention://agent/<uuid>)` — the server's explicit-pick syntax.
 * The picker opens ONLY directly after a Role mention; a `#` after a plain
 * Agent (or anywhere else — headings, channels) keeps its normal meaning.
 * Disabled tiers are shown but not selectable — picking one would only 409
 * at send.
 */
/**
 * The preceding agent mention at `from`, plus whether it targets a Role. The
 * node carries no subtype (Roles serialize as `mention://agent/<uuid>`), so the
 * Role check resolves the id against the cached agent list.
 */
function roleMentionAt(
  qc: QueryClient,
  doc: ProseMirrorNode,
  from: number,
): { pos: number; node: ProseMirrorNode; role: string | null } | null {
  let found: { pos: number; node: ProseMirrorNode } | null = null;
  // `shouldShow` can run against a range measured on the incoming transaction
  // while `doc` is still the previous state; clamp so the range stays valid.
  const to = Math.min(from, doc.content.size);
  doc.nodesBetween(Math.max(0, to - 6), to, (node, pos) => {
    if (node.type.name === "mention" && node.attrs.type === "agent") {
      found = { pos, node };
    }
  });
  if (!found) return null;
  const resolved: { pos: number; node: ProseMirrorNode } = found;
  const wsId = getCurrentWsId();
  const cached = (qc.getQueryData(workspaceKeys.agents(wsId ?? "")) ?? []) as Agent[];
  const roleTypeEnabled =
    !!wsId && featureFlagEnabled(configStore.getState().featureFlags, AGENT_ROLE_TYPE_FLAG);
  const target = cached.find((agent) => agent.id === resolved.node.attrs.id);
  if (!roleTypeEnabled || !target || !isRoleAgent(target)) return null;
  return { pos: resolved.pos, node: resolved.node, role: target.tier_role || null };
}

/**
 * True when the M-359/M-660 `#tier` picker claims the `#` at `from` (a Role
 * mention directly precedes it and has a tier table). Shared with the `#`
 * issue picker so it yields instead of stacking a second menu (M-944).
 */
export function isTierPickTriggerAt(qc: QueryClient, doc: ProseMirrorNode, from: number): boolean {
  return roleMentionAt(qc, doc, from)?.role != null;
}

export function createTierPickSuggestion(
  qc: QueryClient,
): Omit<SuggestionOptions<TierPickItem>, "editor"> {
  const pluginKey = new PluginKey("tierPickSuggestion");

  return {
    char: "#",
    pluginKey,
    allowSpaces: false,
    items: async ({ query, editor }) => {
      // No range here in v3 — the cursor sits just past the trigger, same
      // spot `shouldShow` gated on, so resolve the preceding Role from it.
      const found = roleMentionAt(qc, editor.state.doc, editor.state.selection.from);
      const wsId = getCurrentWsId();
      if (!found?.role || !wsId) return [];
      // The comment composer does not mount the role-scoped query. Fetch it
      // here so an unloaded list never falls back to unscoped tiers, and a
      // failed request offers nothing rather than a stale/empty suggestion.
      try {
        const tiers = await qc.fetchQuery(modelTiersOptions(wsId, found.role));
        // M-660: each row names the active member's runtime and model, so the
        // member lists must be in the cache before the first paint.
        // ensureQueryData reads an existing list and fetches a missing one
        // once — it never re-requests on a keystroke.
        await Promise.all(
          tiers.map((tier) =>
            qc.ensureQueryData(modelTierMembersOptions(wsId, tier.id)).catch(() => []),
          ),
        );
      } catch {
        return [];
      }
      return buildTierPickItems(qc, query, found.role);
    },
    shouldShow: ({ editor, range, transaction }) => {
      const found = roleMentionAt(qc, transaction?.doc ?? editor.state.doc, range.from);
      return isTriggerArmedAt(editor, range.from) && found?.role != null;
    },
    command: ({ editor, range, props }) => {
      // The trigger is spent either way; dismissing must not touch it again.
      autoTierTriggerEditors.delete(editor);
      const found = roleMentionAt(qc, editor.state.doc, range.from);
      if (!found?.role) return;
      if (props.isAuto) {
        // M-660 Auto: no explicit tier. Drop the transient `#` and leave the
        // plain `@Role ` mention — the same result as Esc or Space.
        stripTransientTierTrigger(editor, range);
        editor.chain().focus().run();
        return;
      }
      const currentLabel = String(found.node.attrs.label ?? "");
      const base = currentLabel.includes("#") ? currentLabel.slice(0, currentLabel.indexOf("#")) : currentLabel;
      const tr = editor.state.tr;
      tr.setNodeMarkup(found.pos, undefined, { ...found.node.attrs, label: `${base}#${props.name}` });
      tr.delete(range.from, range.to);
      editor.view.dispatch(tr);
      editor.chain().focus().run();
    },
    render: createSuggestionPopupRender<TierPickItem, TierPickItem, MentionListRef, { items: TierPickItem[]; command: (item: TierPickItem) => void }>({
      pluginKey,
      component: TierPickList,
      getProps: (props) => ({ items: props.items, query: props.query, command: props.command }),
      onKeyDown: (ref, props) => ref?.onKeyDown(props) ?? false,
      // M-660: Esc, Space and outside clicks must leave `@Role `, not `@Role#`.
      // Only the `#` this pick inserted is removed (see autoTierTriggerEditors).
      onDismiss: (props) => {
        dismissAutoTierTrigger(props.editor, props.range);
      },
    }),
  };
}

/** Standalone `#tier` picker extension (M-359). See createTierPickSuggestion. */
export function createTierPickExtension(qc: QueryClient) {
  return Extension.create({
    name: "tierPick",
    addProseMirrorPlugins() {
      return [Suggestion({ ...createTierPickSuggestion(qc), editor: this.editor })];
    },
  });
}
