"use client";

import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { getCurrentWsId } from "@multica/core/platform";
import { flattenIssueBuckets, issueKeys } from "@multica/core/issues/queries";
import { selectRecentIssues, useRecentIssuesStore } from "@multica/core/issues/stores";
import { issueStatusCategory } from "@multica/core/issues";
import { useIssueStatuses } from "@multica/core/issue-statuses/hooks";
import { agentListOptions, modelTierMembersOptions, modelTiersOptions, workspaceKeys } from "@multica/core/workspace/queries";
import {
  providerDisplayName,
  runtimeDisplayLabel,
  runtimeListOptions,
  runtimeModelDisplayName,
} from "@multica/core/runtimes";
import { projectKeys } from "@multica/core/projects/queries";
import { docKeys, docTreeOptions } from "@multica/core/docs";
import { AGENT_ROLE_TYPE_FLAG } from "@multica/core/feature-flags";
import { configStore, featureFlagEnabled } from "@multica/core/config";
import { useAuthStore } from "@multica/core/auth";
import { canAssignAgentToIssue } from "@multica/core/permissions";
import { isAgentRuntimeBound, isRoleAgent } from "@multica/core/agents";
import { searchIssues, searchProjects } from "@multica/core/search-index";
import {
  isIssueDirectHit,
  isProjectDirectHit,
} from "@multica/core/search/cancelled-rank";
import { isImeComposing } from "@multica/core/utils";
import { isMentionBoundaryAfter } from "@multica/core/markdown";
import type {
  Issue,
  ListIssuesCache,
  ListProjectsResponse,
  MemberWithUser,
  Agent,
  ModelTierMember,
  Squad,
  DocSummary,
  DocTree,
  SearchIssueResult,
} from "@multica/core/types";
import { FileText, ListTodo } from "@multica/ui/icons";
import { ActorAvatar } from "../../common/actor-avatar";
import { ProviderLogo } from "../../runtimes/components/provider-logo";
import { StatusIcon } from "../../issues/components/status-icon";
import { ProjectIcon } from "../../projects/components/project-icon";
import { ArchivedProjectTag } from "../../projects/components/project-archive";
import { useT } from "../../i18n";
import { Badge } from "@multica/ui/components/ui/badge";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@multica/ui/components/ui/tooltip";
import { cn } from "@multica/ui/lib/utils";
import type { IssueStatus, IssueStatusCategory, ProjectStatus } from "@multica/core/types";
import { PROJECT_STATUS_CONFIG } from "@multica/core/projects/config";
import { Extension, type Editor } from "@tiptap/core";
import Suggestion, { type SuggestionOptions } from "@tiptap/suggestion";
import type { Node as ProseMirrorNode } from "@tiptap/pm/model";
import { PluginKey } from "@tiptap/pm/state";
import {
  getRecencyMap,
  recordMentionUsage,
  sortUserItemsByRecency,
} from "./mention-recency";
import { matchesPinyin } from "./pinyin-match";
import {
  createSuggestionPopupRender,
} from "./suggestion-popup";
import {
  isPickerAcceptKey,
  pickerNavigationDirection,
} from "../../common/picker-keys";
import { armSuggestionTrigger, isTriggerArmedAt } from "./suggestion-trigger-arming";
import { blockedReasonLabel } from "../../issues/blocked-trigger-copy";
import { stripMentionMarkdown } from "../../issues/utils/strip-mention-markdown";
import { isFutureCooldown, tierAllMembersCooling } from "../../issues/components/pickers/tier-pick-tree";
import { scoreText } from "../../search/matching";
import {
  boostRecentlyVisitedIssues,
  getRecentDocIdSet,
  withRecentVisitBonus,
} from "../../search/recent-boost";

// Types

export interface MentionItem {
  id: string;
  label: string;
  type: "member" | "agent" | "preset" | "squad" | "issue" | "project" | "doc" | "all";
  /** Optional grouping hint for injected context items. */
  group?: "current" | "recent" | "search";
  /** Secondary text shown beside the label (e.g. issue title) */
  description?: string;
  /** Issue status for StatusIcon rendering */
  status?: IssueStatus;
  /**
   * The category that status behaves as, carried from the issue payload so the
   * list never has to resolve a custom key itself. Both the glyph and the
   * "closed / demoted" rules read this — comparing the raw key left a custom
   * done status looking and ranking like active work. (MUL-6243)
   */
  statusCategory?: IssueStatusCategory;
  /** Project emoji/icon snapshot for ProjectIcon rendering */
  icon?: string | null;
  /** Project status snapshot for recent/current project rendering */
  projectStatus?: ProjectStatus;
  /** Archived projects stay mentionable; search ranks them last. */
  projectArchived?: boolean;
  /** Where server/local issue search matched, used for recent-visit boost guardrails. */
  matchSource?: SearchIssueResult["match_source"];
  /** Present when the target should remain discoverable but cannot be selected. */
  disabledReason?: "agent_runtime_required";
  /**
   * A Role (M-499) renders with a Role badge but inserts as a plain agent
   * mention — the node type, `mention://agent/<uuid>` serialization and the
   * `#tier` suffix path are identical for Roles and Agents.
   */
  isRole?: boolean;
}

interface MentionListProps {
  items: MentionItem[];
  query: string;
  command: (item: MentionItem) => void;
  /** Chat context picker: fewer server issues, all server matches under "Search". */
  contextSearch?: boolean;
}

export interface MentionListRef {
  onKeyDown: (props: { event: KeyboardEvent }) => boolean;
}

// Group items by section

interface MentionGroup {
  label: string;
  items: MentionItem[];
}

// Default and tie-break order across the five standard mention sections.
// Empty queries use this order directly (with RecentMentions above when the
// user has local mention recency); non-empty queries rank by best match score
// and fall back to this order on ties (MUL-11002, MUL-11155).
const STANDARD_GROUP_ORDER = ["Agents", "Members", "Docs", "Projects", "Issues"] as const;
const SERVER_ONLY_SCORE = 10;
const TOP_GROUP_SCORE_SAMPLE = 3;

function isAiActor(item: MentionItem): boolean {
  return item.type === "agent" || item.type === "squad";
}

function isRecentMentionCandidate(item: MentionItem): boolean {
  return (
    !item.group &&
    !item.disabledReason &&
    (item.type === "member" || item.type === "agent" || item.type === "squad")
  );
}

function mentionItemScore(item: MentionItem, q: string): number {
  if (!q) return 0;
  if (item.type === "all") {
    if (q === "all" || q === "all members") return 100;
    if ("all".startsWith(q) || "all members".startsWith(q)) return 80;
    return scoreText(item.label, q);
  }
  if (item.type === "issue") {
    if (isIssueDirectHit({ identifier: item.label, title: item.description }, q)) return 100;
    return Math.max(scoreText(item.description ?? "", q), SERVER_ONLY_SCORE);
  }
  if (item.type === "project") {
    return Math.max(scoreText(item.label, q), SERVER_ONLY_SCORE);
  }
  return scoreText(item.label, q);
}

function groupTopScore(items: readonly MentionItem[], q: string, sampleLimit?: number): number {
  const slice = sampleLimit !== undefined ? items.slice(0, sampleLimit) : items;
  let best = 0;
  for (const item of slice) {
    best = Math.max(best, mentionItemScore(item, q));
  }
  return best;
}

function groupItems(
  items: MentionItem[],
  query: string,
  recentOrder?: ReadonlyMap<string, number>,
): MentionGroup[] {
  const current: MentionItem[] = [];
  const recent: MentionItem[] = [];
  const search: MentionItem[] = [];
  const recentMentions: MentionItem[] = [];
  const agents: MentionItem[] = [];
  const members: MentionItem[] = [];
  const issues: MentionItem[] = [];
  const projects: MentionItem[] = [];
  const docs: MentionItem[] = [];
  const cancelled: MentionItem[] = [];

  const q = query.trim().toLowerCase();

  for (const item of items) {
    if (isDemotedCancelled(item, query)) {
      cancelled.push(item);
    } else if (item.group === "current") {
      current.push(item);
    } else if (item.group === "recent") {
      recent.push(item);
    } else if (item.group === "search") {
      search.push(item);
    } else if (!q && recentOrder?.has(mentionItemKey(item))) {
      recentMentions.push(item);
    } else if (item.type === "issue") {
      issues.push(item);
    } else if (item.type === "project") {
      projects.push(item);
    } else if (item.type === "doc") {
      docs.push(item);
    } else if (isAiActor(item)) {
      agents.push(item);
    } else {
      members.push(item);
    }
  }

  if (recentMentions.length > 1 && recentOrder) {
    recentMentions.sort(
      (a, b) =>
        (recentOrder.get(mentionItemKey(a)) ?? Number.MAX_SAFE_INTEGER) -
        (recentOrder.get(mentionItemKey(b)) ?? Number.MAX_SAFE_INTEGER),
    );
  }
  if (!q && agents.length > 1) {
    agents.sort((a, b) => Number(Boolean(a.disabledReason)) - Number(Boolean(b.disabledReason)));
  }

  const groups: MentionGroup[] = [];
  if (current.length > 0) groups.push({ label: "Current", items: current });
  if (recent.length > 0) groups.push({ label: "Recent", items: recent });
  if (search.length > 0) groups.push({ label: "Search", items: search });
  if (recentMentions.length > 0) groups.push({ label: "RecentMentions", items: recentMentions });

  const standard: Array<{
    label: (typeof STANDARD_GROUP_ORDER)[number];
    items: MentionItem[];
    score: number;
  }> = [];
  if (agents.length > 0) standard.push({ label: "Agents", items: agents, score: groupTopScore(agents, q) });
  if (members.length > 0) standard.push({ label: "Members", items: members, score: groupTopScore(members, q) });
  if (docs.length > 0) standard.push({ label: "Docs", items: docs, score: groupTopScore(docs, q, TOP_GROUP_SCORE_SAMPLE) });
  if (projects.length > 0) standard.push({ label: "Projects", items: projects, score: groupTopScore(projects, q, TOP_GROUP_SCORE_SAMPLE) });
  if (issues.length > 0) standard.push({ label: "Issues", items: issues, score: groupTopScore(issues, q, TOP_GROUP_SCORE_SAMPLE) });

  if (q) {
    standard.sort(
      (a, b) =>
        b.score - a.score ||
        STANDARD_GROUP_ORDER.indexOf(a.label) - STANDARD_GROUP_ORDER.indexOf(b.label),
    );
  }
  for (const group of standard) {
    groups.push({ label: group.label, items: group.items });
  }
  // Always last: no cancelled row of any type may precede a live one.
  if (cancelled.length > 0) groups.push({ label: "Cancelled", items: cancelled });
  return groups;
}

// MentionList — the popup rendered inside the editor

const MAX_ITEMS = 20;
const MAX_RECENT_MENTIONS = 3;
const EMPTY_QUERY_AGENT_QUOTA = 4;
const EMPTY_QUERY_AGENT_QUOTA_WITH_RECENT = 3;
const RESERVED_AGENT_SLOTS = 4;
const RESERVED_MEMBER_SLOTS = 4;
const RESERVED_PROJECT_SLOTS = 5;
const RESERVED_DOC_SLOTS = 5;
/** Docs offered before anything is typed: the most recently updated. */
const RECENT_DOC_ITEMS = 5;
const MATCHED_DOC_ITEMS = 8;
const SERVER_ISSUE_SEARCH_LIMIT = 20;
const SERVER_CONTEXT_SEARCH_LIMIT = 8;
const SERVER_PROJECT_SEARCH_LIMIT = 8;
const SERVER_SEARCH_DEBOUNCE_MS = 150;

function mentionItemKey(item: MentionItem): string {
  return `${item.type}:${item.id}`;
}

function mergeMentionItems(
  ...itemGroups: MentionItem[][]
): MentionItem[] {
  const seen = new Set<string>();
  const merged: MentionItem[] = [];

  for (const item of itemGroups.flat()) {
    const key = mentionItemKey(item);
    if (seen.has(key)) continue;
    seen.add(key);
    merged.push(item);
  }

  return merged;
}

/**
 * Cancelled work is abandoned work: keep it reachable, but never ahead of a
 * live match and never at the cost of a live match's slot.
 *
 * Two independent reasons the picker needs this even though the search API
 * already ranks cancelled results last:
 *
 * 1. Cached rows are merged BEFORE the server rows and the list is only then
 *    truncated to MAX_ITEMS, so a locally cached cancelled issue outranks every
 *    backend-ranked result and can push active work out of the window.
 * 2. Context mentions aggregate two independently ranked responses — issues
 *    then projects, both tagged `search` — so a cancelled project still lands
 *    above a live issue. Per-type ranking cannot fix a cross-type list.
 *
 * Exempt, matching the server and the other search surfaces:
 *
 * - Direct hits. An exact identifier, a bare number, or a full title means the
 *   user is targeting that one record; demoting it hides exactly what they
 *   asked for. Shared with the backend rule via isIssueDirectHit /
 *   isProjectDirectHit so the three surfaces cannot drift.
 * - The curated `current` / `recent` groups. They are explicit context rather
 *   than relevance hits, and "Current" has to survive the truncation even when
 *   the issue being viewed is itself cancelled.
 */
function isDemotedCancelled(item: MentionItem, query: string): boolean {
  if (isPinnedAboveTruncation(item, query)) return false;
  if (item.type === "issue") return item.statusCategory === "closed";
  if (item.type === "project") return item.projectStatus === "cancelled";
  return false;
}

/**
 * Rows that must survive the MAX_ITEMS truncation: curated context and direct
 * hits. Exempting a direct hit from the demotion is not enough on its own —
 * `slice(0, MAX_ITEMS)` runs on the merged list, so a direct hit sitting behind
 * 20 cached candidates would still be cut. Pinning it to the front is what
 * actually keeps the record the user typed in full reachable, and it mirrors the
 * server, which already ranks direct hits first.
 *
 * Issue mention rows carry the identifier in `label` and the title in
 * `description`; project rows carry the title in `label`.
 */
function isPinnedAboveTruncation(item: MentionItem, query: string): boolean {
  if (item.group === "current" || item.group === "recent") return true;
  const q = query.trim().toLowerCase();
  if (!q) return false;
  if (item.type === "issue") {
    return isIssueDirectHit(
      { identifier: item.label, title: item.description },
      query,
    );
  }
  if (item.type === "project") {
    return isProjectDirectHit({ title: item.label }, query);
  }
  if (
    item.type === "doc" ||
    item.type === "member" ||
    item.type === "agent" ||
    item.type === "squad"
  ) {
    return item.label.trim().toLowerCase() === q;
  }
  return false;
}

/**
 * Stable three-tier partition applied BEFORE the MAX_ITEMS truncation, so
 * cancelled rows give up their slot rather than merely their position:
 *
 *   pinned (curated context + direct hits) → live → cancelled
 *
 * Relative order within each tier is untouched, leaving the backend ranking in
 * charge of everything else. groupItems() then renders the cancelled tier as the
 * trailing section.
 */
function demoteCancelledItems(items: MentionItem[], query: string): MentionItem[] {
  const pinned: MentionItem[] = [];
  const live: MentionItem[] = [];
  const cancelled: MentionItem[] = [];

  for (const item of items) {
    if (isPinnedAboveTruncation(item, query)) pinned.push(item);
    else if (isDemotedCancelled(item, query)) cancelled.push(item);
    else live.push(item);
  }

  return pinned.length > 0 || cancelled.length > 0
    ? [...pinned, ...live, ...cancelled]
    : items;
}

function selectRecentMentionOrder(
  items: MentionItem[],
  recency: Record<string, number>,
): Map<string, number> {
  const ranked = items
    .filter((item) => isRecentMentionCandidate(item) && (recency[mentionItemKey(item)] ?? 0) > 0)
    .toSorted(
      (a, b) =>
        (recency[mentionItemKey(b)] ?? 0) - (recency[mentionItemKey(a)] ?? 0),
    )
    .slice(0, MAX_RECENT_MENTIONS);

  const order = new Map<string, number>();
  ranked.forEach((item, index) => {
    order.set(mentionItemKey(item), index);
  });
  return order;
}

/**
 * Prepares the empty-query mention list so both Agents (including squads) and
 * Members stay visible above the 300px fold in large workspaces, while
 * returning users still get their top 3 recently mentioned actors pinned in a
 * deduplicated Recent section at the top (MUL-11155).
 *
 * Runnable agents/squads take the empty-query Agents quota ahead of unbound
 * (disabled) ones so offline agents never crowd out invocable ones. Remaining
 * slots up to MAX_ITEMS preserve Docs and Projects reservations and fill with
 * Members (and any trailing resources when the workspace is small).
 */
function truncateEmptyQueryMentionItems(
  items: MentionItem[],
  recency: Record<string, number>,
  selectedKey: string | null,
): { displayItems: MentionItem[]; recentOrder: Map<string, number> } {
  const recentOrder = selectRecentMentionOrder(items, recency);
  const agentQuota =
    recentOrder.size > 0
      ? EMPTY_QUERY_AGENT_QUOTA_WITH_RECENT
      : EMPTY_QUERY_AGENT_QUOTA;

  const nonRecentAi = items.filter(
    (item) => !item.group && isAiActor(item) && !recentOrder.has(mentionItemKey(item)),
  );
  const runnableAi = nonRecentAi.filter((item) => !item.disabledReason);
  const disabledAi = nonRecentAi.filter((item) => Boolean(item.disabledReason));
  const pickedAi = new Set<MentionItem>([
    ...runnableAi,
    ...disabledAi,
  ].slice(0, agentQuota));

  // Drop overflow agents/squads beyond the empty-query quota so a large agent
  // roster cannot push Members below the initial 300px viewport fold.
  const quotaFiltered = items.filter(
    (item) =>
      item.group ||
      !isAiActor(item) ||
      recentOrder.has(mentionItemKey(item)) ||
      pickedAi.has(item),
  );

  // Compute the normal empty-query list independently of `selectedKey` so
  // moving the highlight never alters which items are rendered.
  const kept = new Set<MentionItem>();
  const keptOrder: MentionItem[] = [];
  const tryKeep = (item: MentionItem): boolean => {
    if (kept.has(item) || kept.size >= MAX_ITEMS) return false;
    kept.add(item);
    keptOrder.push(item);
    return true;
  };

  if (quotaFiltered.length <= MAX_ITEMS) {
    for (const item of quotaFiltered) tryKeep(item);
  } else {
    for (const item of quotaFiltered) {
      if (recentOrder.has(mentionItemKey(item))) tryKeep(item);
    }
    for (const item of pickedAi) tryKeep(item);
    for (const item of quotaFiltered
      .filter((i) => i.type === "project" && !isDemotedCancelled(i, ""))
      .slice(0, RESERVED_PROJECT_SLOTS)) {
      tryKeep(item);
    }
    for (const item of quotaFiltered
      .filter((i) => i.type === "doc")
      .slice(0, RESERVED_DOC_SLOTS)) {
      tryKeep(item);
    }
    for (const item of quotaFiltered) {
      if (kept.size >= MAX_ITEMS) break;
      tryKeep(item);
    }
  }

  // Only if an already-selected item would be displaced, swap out the single
  // lowest-priority item so Enter still commits what the user highlighted.
  const selected = items.find((item) => mentionItemKey(item) === selectedKey);
  if (selected && !kept.has(selected)) {
    if (kept.size >= MAX_ITEMS && keptOrder.length > 0) {
      kept.delete(keptOrder.pop()!);
    }
    kept.add(selected);
  }

  const displayItems = items.filter((item) => kept.has(item));
  return { displayItems, recentOrder };
}

/**
 * Cuts a non-empty search list to MAX_ITEMS independently of `selectedKey`
 * (preserving curated context and exact/direct hits first, then allocating
 * per-group reservations round-robin from the remaining budget, then filling
 * in order). Only when a late result would displace the already-highlighted
 * `selectedKey` does it swap out the single lowest-priority item — so arrow
 * navigation across rendered rows never alters the candidate list (MUL-11155).
 */
function truncateMentionItems(
  items: MentionItem[],
  query: string,
  selectedKey: string | null,
): MentionItem[] {
  if (items.length <= MAX_ITEMS) return items;

  const kept = new Set<MentionItem>();
  const keptOrder: MentionItem[] = [];
  const tryKeep = (item: MentionItem): boolean => {
    if (kept.has(item) || kept.size >= MAX_ITEMS) return false;
    kept.add(item);
    keptOrder.push(item);
    return true;
  };

  // 1. Keep curated context (`current` / `recent`) and exact/direct hits
  //    (member/agent/squad full name, doc title, issue identifier/number/title,
  //    project title) before allocating per-group reservations.
  for (const item of items) {
    if (kept.size >= MAX_ITEMS) break;
    if (isPinnedAboveTruncation(item, query)) tryKeep(item);
  }

  // 2. Allocate per-group reservations round-robin from the remaining budget
  //    within MAX_ITEMS, counting already-kept items toward each group's cap.
  const pools: Array<{
    items: MentionItem[];
    cap: number;
    taken: number;
    cursor: number;
  }> = [
    {
      items: items.filter((item) => item.type === "project" && !isDemotedCancelled(item, query)),
      cap: RESERVED_PROJECT_SLOTS,
      taken: 0,
      cursor: 0,
    },
    {
      items: items.filter((item) => item.type === "doc"),
      cap: RESERVED_DOC_SLOTS,
      taken: 0,
      cursor: 0,
    },
    {
      items: items.filter((item) => !item.group && isAiActor(item) && !item.disabledReason),
      cap: RESERVED_AGENT_SLOTS,
      taken: 0,
      cursor: 0,
    },
    {
      items: items.filter((item) => !item.group && item.type === "member"),
      cap: RESERVED_MEMBER_SLOTS,
      taken: 0,
      cursor: 0,
    },
  ];
  for (const pool of pools) {
    for (const item of pool.items) {
      if (kept.has(item)) pool.taken++;
    }
  }

  let progressed = true;
  while (kept.size < MAX_ITEMS && progressed) {
    progressed = false;
    for (const pool of pools) {
      if (kept.size >= MAX_ITEMS) break;
      if (pool.taken >= pool.cap) continue;
      while (pool.cursor < pool.items.length) {
        const candidate = pool.items[pool.cursor++]!;
        if (tryKeep(candidate)) {
          pool.taken++;
          progressed = true;
          break;
        }
      }
    }
  }

  // 3. Fill any remaining slots in original order.
  for (const item of items) {
    if (kept.size >= MAX_ITEMS) break;
    tryKeep(item);
  }

  // 4. Only if an already-selected item was displaced by new results, evict
  //    the single lowest-priority item to preserve the highlight.
  const selected = items.find((item) => mentionItemKey(item) === selectedKey);
  if (selected && !kept.has(selected)) {
    if (kept.size >= MAX_ITEMS && keptOrder.length > 0) {
      kept.delete(keptOrder.pop()!);
    }
    kept.add(selected);
  }

  return items.filter((item) => kept.has(item));
}

type MentionFilterTab = "all" | "actors" | "objects";

function isMentionActorType(type: MentionItem["type"]): boolean {
  return type === "member" || type === "agent" || type === "squad" || type === "all";
}

function isMentionObjectType(type: MentionItem["type"]): boolean {
  return type === "issue" || type === "project" || type === "doc";
}

export const MentionList = forwardRef<MentionListRef, MentionListProps>(
  function MentionList({ items, query, command, contextSearch = false }, ref) {
    const { t } = useT("editor");
    const wsId = getCurrentWsId() ?? "";
    const { colorOf: statusColorOf, iconOf: statusIconOf } = useIssueStatuses(wsId);
    const recentIssues = useRecentIssuesStore(selectRecentIssues(wsId || null));
    const recentIssueIds = useMemo(
      () => new Set(recentIssues.map((entry) => entry.id)),
      [recentIssues],
    );
    const [activeTab, setActiveTab] = useState<MentionFilterTab>("all");
    const [tabsAvailable, setTabsAvailable] = useState(false);
    // Selection is tracked by item identity, NOT by a positional index. The
    // list is re-bucketed by groupItems() and grows asynchronously (server
    // search results), so a slot index is not a stable target — the row under
    // index N changes as the list reorders. selectedKey pins the highlight to
    // a specific item; the numeric index is derived from it against the SAME
    // order the popup renders (orderedItems). null means "no explicit pick yet"
    // → the first rendered row is highlighted by default.
    const [selectedKey, setSelectedKey] = useState<string | null>(null);
    const [serverItems, setServerItems] = useState<MentionItem[]>([]);
    const [isSearching, setIsSearching] = useState(false);
    const [searchedQuery, setSearchedQuery] = useState("");
    const itemRefs = useRef<(HTMLButtonElement | null)[]>([]);
    const normalizedQuery = query.trim();
    // M-633: presets pin a tier, and only Roles pick tiers. Scope the rows
    // to presets whose agent is a Role (flag-on); plain-Agent presets stay
    // stored but are no longer offered. Flag off = empty, as before.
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
    const presetItems: MentionItem[] = (roleTypeEnabled ? presetRows : [])
      .filter((preset) => roleIds.has(preset.agent_id))
      .filter((preset) => !normalizedQuery ||
        preset.name.toLowerCase().includes(normalizedQuery.toLowerCase()) ||
        preset.agent_name.toLowerCase().includes(normalizedQuery.toLowerCase()))
      .map((preset) => ({
        id: preset.id,
        label: preset.name,
        description: `${preset.agent_name} · ${preset.tier_name}`,
        type: "preset",
      }));

    useEffect(() => {
      const q = normalizedQuery;
      setServerItems([]);

      if (!q) {
        setIsSearching(false);
        setSearchedQuery("");
        return;
      }

      const wsId = getCurrentWsId();
      if (!wsId) {
        setIsSearching(false);
        setSearchedQuery(q);
        return;
      }

      let cancelled = false;
      const controller = new AbortController();
      setIsSearching(true);

      const timer = setTimeout(() => {
        void (async () => {
          try {
            // One search failing must not discard the other's results.
            const [issues, projects] = await Promise.allSettled([
              searchIssues({
                q,
                limit: contextSearch ? SERVER_CONTEXT_SEARCH_LIMIT : SERVER_ISSUE_SEARCH_LIMIT,
                include_closed: true,
                signal: controller.signal,
              }),
              searchProjects({
                q,
                limit: SERVER_PROJECT_SEARCH_LIMIT,
                include_closed: true,
                include_archived: true,
                signal: controller.signal,
              }),
            ]);
            if (!cancelled && !controller.signal.aborted) {
              const results = [
                ...(issues.status === "fulfilled" ? issues.value.issues.map(issueToMention) : []),
                ...(projects.status === "fulfilled" ? projects.value.projects.map(projectToMention) : []),
              ];
              setServerItems(
                contextSearch
                  ? results.map((item) => ({ ...item, group: "search" as const }))
                  : results,
              );
            }
          } catch {
            // Malformed response: keep the synchronous cache results.
          } finally {
            if (!cancelled && !controller.signal.aborted) {
              setSearchedQuery(q);
              setIsSearching(false);
            }
          }
        })();
      }, SERVER_SEARCH_DEBOUNCE_MS);

      return () => {
        cancelled = true;
        clearTimeout(timer);
        controller.abort();
      };
    }, [contextSearch, normalizedQuery]);

    const hasBothCategories = useMemo(() => {
      let hasActor = false;
      let hasObject = false;
      for (const item of items) {
        if (isMentionActorType(item.type)) hasActor = true;
        else if (isMentionObjectType(item.type)) hasObject = true;
        if (hasActor && hasObject) return true;
      }
      return false;
    }, [items]);

    useEffect(() => {
      if (hasBothCategories) {
        setTabsAvailable(true);
      }
    }, [hasBothCategories]);

    // Never silently drop a user's explicit category choice when a query narrows
    // sync items to another category or while async server search is in flight.
    const showCategoryTabs = hasBothCategories || tabsAvailable || activeTab !== "all";
    const effectiveTab: MentionFilterTab = activeTab;

    const matchesTab = useCallback(
      (item: MentionItem): boolean => {
        if (effectiveTab === "all") return true;
        if (effectiveTab === "actors") return isMentionActorType(item.type);
        return isMentionObjectType(item.type);
      },
      [effectiveTab],
    );

    const { displayItems, recentOrder } = useMemo(() => {
      const currentServerItems = (searchedQuery === normalizedQuery ? serverItems : []).filter(matchesTab);
      const tabItems = items.filter(matchesTab);
      if (!normalizedQuery) {
        const demoted = demoteCancelledItems(
          activeTab === "objects" ? tabItems : mergeMentionItems(tabItems, presetItems),
          normalizedQuery,
        );
        const recency = wsId ? getRecencyMap(wsId) : {};
        return truncateEmptyQueryMentionItems(demoted, recency, selectedKey);
      }

      // Separate context/people/doc sync items from cached issue/project rows
      // so ranked searchIssues / searchProjects results always lead over
      // unranked list-cache fallbacks (MUL-11002).
      const contextAndPeople: MentionItem[] = [];
      const syncDocs: MentionItem[] = [];
      const cachedResources: MentionItem[] = [];
      for (const item of tabItems) {
        if (item.group === "current" || item.group === "recent") {
          contextAndPeople.push(item);
        } else if (item.type === "doc") {
          syncDocs.push(contextSearch ? { ...item, group: "search" as const } : item);
        } else if (item.type === "issue" || item.type === "project") {
          cachedResources.push(item);
        } else {
          contextAndPeople.push(item);
        }
      }
      // Fork presets (Roles/tier rows) keep their lead over server results,
      // ahead of the doc sync items, as when they merged ahead of
      // currentServerItems.
      contextAndPeople.push(...presetItems);

      const merged = mergeMentionItems(
        contextAndPeople,
        syncDocs,
        currentServerItems,
        cachedResources,
      );

      const demoted = demoteCancelledItems(merged, normalizedQuery);
      // Apply lightweight client-side recent-visit boost to live non-context issues.
      const boosted = boostMentionIssueRows(demoted, recentIssueIds, normalizedQuery);
      return {
        displayItems: truncateMentionItems(boosted, normalizedQuery, selectedKey),
        recentOrder: undefined,
      };
    }, [activeTab, contextSearch, items, matchesTab, normalizedQuery, presetItems, recentIssueIds, searchedQuery, selectedKey, serverItems, wsId]);

    // The single index space for selection. groupItems() re-buckets displayItems
    // (current → recent → search → recentMentions → agents → members → docs →
    // projects → issues); orderedItems is exactly what the popup renders, top
    // to bottom. Keyboard nav, Enter, clicks, highlight, and scroll all index
    // THIS, so the highlighted row always equals the committed item — there is
    // no second "data order" to drift against.
    const groups = useMemo(
      () => groupItems(displayItems, normalizedQuery, recentOrder),
      [displayItems, normalizedQuery, recentOrder],
    );
    const orderedItems = useMemo(() => groups.flatMap((g) => g.items), [groups]);

    // Derive the numeric index from the pinned identity. If the selected item
    // is no longer in the list (query narrowed it away) or nothing is picked
    // yet, fall back to the first row. This self-heals across reorders and
    // async result arrival without ever force-resetting an active selection.
    const selectedIndex = useMemo(() => {
      const firstSelectable = orderedItems.findIndex((item) => !item.disabledReason);
      if (selectedKey === null) return firstSelectable;
      const i = orderedItems.findIndex((it) => mentionItemKey(it) === selectedKey);
      return i === -1 || orderedItems[i]?.disabledReason
        ? firstSelectable
        : i;
    }, [orderedItems, selectedKey]);

    useEffect(() => {
      if (selectedIndex >= 0) {
        itemRefs.current[selectedIndex]?.scrollIntoView({ block: "nearest" });
      }
    }, [selectedIndex]);

    const selectItem = useCallback(
      (item: MentionItem | undefined) => {
        if (!item || item.disabledReason) return;
        const wsId = getCurrentWsId();
        if (wsId) recordMentionUsage(wsId, item);
        command(item);
      },
      [command],
    );

    useImperativeHandle(ref, () => ({
      onKeyDown: ({ event }) => {
        // IME is composing — don't intercept Enter/Arrow as picker actions;
        // those keys belong to the IME (Enter commits composition, etc).
        if (isImeComposing(event)) return false;
        // Cycle category tabs with Left/Right only when the query is empty so
        // caret movement inside a typed search string is never hijacked.
        if (
          showCategoryTabs &&
          normalizedQuery === "" &&
          !event.metaKey &&
          !event.ctrlKey &&
          !event.altKey &&
          (event.key === "ArrowLeft" || event.key === "ArrowRight")
        ) {
          const tabs: MentionFilterTab[] = ["all", "actors", "objects"];
          const current = tabs.indexOf(effectiveTab);
          const next =
            event.key === "ArrowRight"
              ? (current + 1) % tabs.length
              : (current + tabs.length - 1) % tabs.length;
          setActiveTab(tabs[next]!);
          setSelectedKey(null);
          return true;
        }
        // Arrow keys plus the Ctrl+N/J/P/K aliases the command bar accepts —
        // see pickerNavigationDirection.
        const direction = pickerNavigationDirection(event);
        if (direction !== null) {
          // With no rows, including while remote search is pending, the picker
          // has nothing to navigate. Let the host editor own the key instead.
          if (orderedItems.length === 0) return false;
          const selectableIndexes = orderedItems.flatMap((item, index) =>
            item.disabledReason ? [] : [index],
          );
          // Rows exist but all are disabled: keep the picker inert rather than
          // moving the caret behind the visible popup.
          if (selectableIndexes.length === 0) return true;
          const current = selectableIndexes.indexOf(selectedIndex);
          const delta =
            direction === "next" ? 1 : selectableIndexes.length - 1;
          const next =
            selectableIndexes[
              ((current === -1 ? 0 : current) + delta) %
                selectableIndexes.length
            ]!;
          setSelectedKey(mentionItemKey(orderedItems[next]!));
          return true;
        }
        // Enter is the canonical accept; plain Tab is an additive alias (see
        // isPickerAcceptKey). Shift/modifier+Tab fall through to focus nav.
        if (isPickerAcceptKey(event)) {
          // An empty picker cannot accept anything, so preserve the editor's
          // newline, submit shortcut, and focus-navigation behavior.
          if (orderedItems.length === 0) return false;
          // A non-empty list can still have no selectable row when every item
          // is disabled. Keep those visible rows inert instead of falling through.
          if (selectedIndex < 0) return true;
          selectItem(orderedItems[selectedIndex]);
          return true;
        }
        return false;
      },
    }));

    const categoryTabsBar = showCategoryTabs ? (
      <div
        role="tablist"
        data-slot="mention-category-tabs"
        className="flex shrink-0 items-center gap-1 border-b border-border/70 bg-muted/30 px-2 py-1.5"
      >
        {(
          [
            { id: "all", label: t(($) => $.mention.tab_all) },
            { id: "actors", label: t(($) => $.mention.tab_people) },
            { id: "objects", label: t(($) => $.mention.tab_objects) },
          ] as const
        ).map((tab) => (
          <button
            key={tab.id}
            type="button"
            role="tab"
            aria-selected={effectiveTab === tab.id}
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => {
              setActiveTab(tab.id);
              setSelectedKey(null);
            }}
            className={cn(
              "rounded-sm px-2 py-0.5 text-micro font-medium transition-colors",
              effectiveTab === tab.id
                ? "bg-surface text-foreground border border-border/80"
                : "text-muted-foreground hover:text-foreground hover:bg-accent/60",
            )}
          >
            {tab.label}
          </button>
        ))}
      </div>
    ) : null;

    if (orderedItems.length === 0) {
      const isWaitingForServer =
        normalizedQuery !== "" &&
        (isSearching || searchedQuery !== normalizedQuery);

      if (categoryTabsBar) {
        return (
          <div
            data-mc="editor-menu"
            data-kind="mention"
            className="flex w-72 flex-col overflow-hidden rounded-md border bg-popover shadow-menu"
          >
            {categoryTabsBar}
            <div className="p-2 text-caption text-muted-foreground">
              {isWaitingForServer
                ? t(($) => $.mention.searching)
                : t(($) => $.mention.no_results)}
            </div>
          </div>
        );
      }

      return (
        <div className="rounded-md border bg-popover p-2 text-caption text-muted-foreground shadow-menu">
          {isWaitingForServer
            ? t(($) => $.mention.searching)
            : t(($) => $.mention.no_results)}
        </div>
      );
    }

    const hasContextGroups = orderedItems.some((item) => item.group === "current" || item.group === "recent");
    const contextLayout = hasContextGroups;
    const groupLabel = (label: string): string => {
      if (label === "Current") return t(($) => $.mention.group_current);
      if (label === "Recent") return t(($) => $.mention.group_recent);
      if (label === "RecentMentions") return t(($) => $.mention.group_recent_mentions);
      if (label === "Search") return t(($) => $.mention.group_search);
      if (label === "Agents") return t(($) => $.mention.group_agents);
      if (label === "Members") return t(($) => $.mention.group_users);
      if (label === "Issues") return t(($) => $.mention.group_issues);
      if (label === "Projects") return t(($) => $.mention.group_projects);
      if (label === "Docs") return t(($) => $.mention.group_docs);
      if (label === "Cancelled") return t(($) => $.mention.group_cancelled);
      return label;
    };

    // Build a flat index mapping: globalIndex → item
    let globalIndex = 0;

    const renderRows = (group: MentionGroup): ReactNode =>
      group.items.map((item) => {
        const idx = globalIndex++;
        return (
          <MentionRow
            key={`${item.type}-${item.id}`}
            item={item}
            statusIcon={item.type === "issue" && item.status ? statusIconOf(item.status) : null}
            statusColor={
              item.type === "issue" && item.status
                ? statusColorOf(item.status)
                : null
            }
            showAgentBadge={group.label !== "Agents"}
            selected={idx === selectedIndex}
            onHover={() => {
              if (!item.disabledReason) setSelectedKey(mentionItemKey(item));
            }}
            onSelect={() => selectItem(item)}
            buttonRef={(el) => { itemRefs.current[idx] = el; }}
          />
        );
      });

    // One scroll container for every group. Previously the context layout made
    // only the "Recent" group scrollable while the rest were `shrink-0`, so a
    // query that mixed context items with search results squeezed Recent toward
    // zero height and its un-clipped rows painted over the groups below it. With
    // a single `overflow-y-auto` flex column the groups simply stack and the
    // whole popup scrolls — no group can collapse onto another. The context
    // variant only differs in width / max-height / chrome.
    return (
      <div
        data-mc="editor-menu"
        data-kind="mention"
        className={cn(
          "flex flex-col overflow-hidden border bg-popover",
          // Height budget: clamp to whichever is smaller — the design max or the
          // viewport-aware `--suggestion-available-height` published by the
          // floating-ui `size` middleware (suggestion-popup.tsx). The var falls
          // back to the design max when the popup renders outside that
          // controller. This is the single height authority; do not add a second
          // fixed max-height above it or the list can overflow the viewport.
          contextLayout
            ? "max-h-[min(420px,var(--suggestion-available-height,420px))] w-96 rounded-lg shadow-floating"
            : "max-h-[min(320px,var(--suggestion-available-height,320px))] w-72 rounded-md shadow-menu",
        )}
      >
        {categoryTabsBar}
        <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain py-1">
          {groups.map((group) => (
            <div key={group.label}>
              <div className="px-3 py-2 text-micro font-semibold uppercase tracking-wide text-muted-foreground">
                {groupLabel(group.label)}
              </div>
              {renderRows(group)}
            </div>
          ))}
        </div>
      </div>
    );
  },
);

// MentionRow — single item in the list

function MentionRow({
  item,
  statusColor,
  statusIcon,
  showAgentBadge = true,
  selected,
  onHover,
  onSelect,
  buttonRef,
}: {
  item: MentionItem;
  statusColor?: string | null;
  statusIcon?: string | null;
  showAgentBadge?: boolean;
  selected: boolean;
  onHover: () => void;
  onSelect: () => void;
  buttonRef: (el: HTMLButtonElement | null) => void;
}) {
  const { t } = useT("editor");
  const { t: issuesT } = useT("issues");
  const { t: tMoct } = useT("moct");
  if (item.type === "issue") {
    // Visually dim closed issues (done/cancelled) so they're distinguishable
    // from active ones in the suggestion list — they're still selectable.
    const isClosed =
      item.statusCategory === "done" || item.statusCategory === "closed";
    return (
      <button
        type="button"
        data-selected={selected || undefined}
        ref={buttonRef}
        className={`flex w-full items-center gap-2.5 px-3 py-2 text-left text-caption transition-colors ${
          selected ? "bg-accent" : "hover:bg-accent/50"
        } ${isClosed ? "opacity-60" : ""}`}
        onMouseDown={(e) => e.preventDefault()}
        onMouseEnter={onHover}
        onClick={onSelect}
      >
        <span className="flex h-7 w-7 shrink-0 items-center justify-center">
          {item.status ? (
            <StatusIcon
              status={item.status}
              category={item.statusCategory}
              color={statusColor}
              icon={statusIcon}
              className="h-3.5 w-3.5"
            />
          ) : (
            <ListTodo className="h-3.5 w-3.5 text-muted-foreground" />
          )}
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-2">
            <span className="shrink-0 font-medium text-muted-foreground">{item.label}</span>
            {item.description && (
              <span
                className={`truncate text-foreground ${isClosed ? "line-through" : ""}`}
              >
                {item.description}
              </span>
            )}
          </span>
        </span>
      </button>
    );
  }

  if (item.type === "project") {
    const projectStatusCfg = item.projectStatus ? PROJECT_STATUS_CONFIG[item.projectStatus] : null;
    return (
      <button
        type="button"
        data-selected={selected || undefined}
        ref={buttonRef}
        className={`flex w-full items-center gap-2.5 px-3 py-2 text-left text-caption transition-colors ${
          selected ? "bg-accent" : "hover:bg-accent/50"
        }`}
        onMouseDown={(e) => e.preventDefault()}
        onMouseEnter={onHover}
        onClick={onSelect}
      >
        <span className="flex h-7 w-7 shrink-0 items-center justify-center">
          <ProjectIcon project={{ icon: item.icon ?? null }} size="sm" />
        </span>
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-foreground">{item.label}</span>
          {item.description && (
            <span className="block truncate text-muted-foreground">
              {stripMentionMarkdown(item.description)}
            </span>
          )}
        </span>
        {item.projectArchived && <ArchivedProjectTag />}
        {projectStatusCfg && (
          <span className={`${projectStatusCfg.dotColor} ml-auto size-1.5 shrink-0 rounded-full`} />
        )}
      </button>
    );
  }

  if (item.type === "doc") {
    return (
      <button
        type="button"
        data-selected={selected || undefined}
        ref={buttonRef}
        className={`flex w-full items-center gap-2.5 px-3 py-2 text-left text-caption transition-colors ${
          selected ? "bg-accent" : "hover:bg-accent/50"
        }`}
        onMouseDown={(e) => e.preventDefault()}
        onMouseEnter={onHover}
        onClick={onSelect}
      >
        <span className="flex h-7 w-7 shrink-0 items-center justify-center">
          <FileText className="h-3.5 w-3.5 text-muted-foreground" />
        </span>
        <span className="min-w-0 flex-1 truncate font-medium text-foreground">
          {item.label}
        </span>
      </button>
    );
  }

  const disabledMessage = item.disabledReason
    ? blockedReasonLabel(item.disabledReason, issuesT, tMoct)
    : null;
  const button = (
    <button
      type="button"
      data-selected={selected || undefined}
      ref={buttonRef}
      aria-disabled={disabledMessage ? true : undefined}
      aria-label={
        disabledMessage ? `${item.label}: ${disabledMessage}` : undefined
      }
      className={`flex w-full items-center gap-2.5 px-3 py-1.5 text-left text-caption transition-colors ${
        selected ? "bg-accent" : disabledMessage ? "" : "hover:bg-accent/50"
      } ${disabledMessage ? "cursor-not-allowed opacity-50" : ""}`}
      onMouseDown={(e) => e.preventDefault()}
      onMouseEnter={onHover}
      onClick={onSelect}
    >
      <ActorAvatar
        actorType={item.type === "all" || item.type === "preset" ? "agent" : item.type}
        actorId={item.id}
        size="sm"
        showStatusDot
      />
      <span className="min-w-0 flex-1">
        <span className="block truncate font-medium">
          {item.type === "all" ? t(($) => $.mention.all_members) : item.label}
        </span>
        {item.description && (
          <span className="block truncate text-micro text-muted-foreground">
            {item.description}
          </span>
        )}
      </span>
      {item.type === "agent" && showAgentBadge && (
        <Badge variant="outline" className="ml-auto text-micro h-4 px-1.5">
          {item.isRole
            ? t(($) => $.mention.role_badge)
            : t(($) => $.mention.agent_badge)}
        </Badge>
      )}
      {item.type === "squad" && (
        <Badge variant="outline" className="ml-auto text-micro h-4 px-1.5">
          {t(($) => $.mention.squad_badge)}
        </Badge>
      )}
    </button>
  );

  if (!disabledMessage) return button;

  return (
    <Tooltip>
      <TooltipTrigger render={button} />
      <TooltipContent side="top" className="max-w-72 text-caption">
        {disabledMessage}
      </TooltipContent>
    </Tooltip>
  );
}

// Suggestion config factory

function issueToMention(
  i: Pick<Issue, "id" | "identifier" | "title" | "status"> &
    Partial<Pick<Issue, "status_category">> &
    Partial<Pick<SearchIssueResult, "match_source">>,
): MentionItem {
  return {
    id: i.id,
    label: i.identifier,
    type: "issue" as const,
    description: i.title,
    status: i.status as IssueStatus,
    statusCategory: issueStatusCategory(i) ?? undefined,
    matchSource: i.match_source,
  };
}

function boostMentionIssueRows(
  items: MentionItem[],
  recentIssueIds: ReadonlySet<string>,
  query: string,
): MentionItem[] {
  if (recentIssueIds.size === 0 || !query) return items;
  // Boost issue rows only within their own section (standard issues vs context
  // search issues), leaving context/pinned/other types untouched.
  const boostBucket = (predicate: (item: MentionItem) => boolean, list: MentionItem[]): MentionItem[] => {
    const indexes: number[] = [];
    const subset: MentionItem[] = [];
    list.forEach((item, index) => {
      if (predicate(item)) {
        indexes.push(index);
        subset.push(item);
      }
    });
    if (subset.length <= 1) return list;
    const boosted = boostRecentlyVisitedIssues(subset, recentIssueIds, query);
    if (boosted === subset) return list;
    const next = [...list];
    indexes.forEach((slot, i) => {
      next[slot] = boosted[i]!;
    });
    return next;
  };
  let out = boostBucket(
    (item) => item.type === "issue" && !item.group && !isDemotedCancelled(item, query),
    items,
  );
  out = boostBucket(
    (item) => item.type === "issue" && item.group === "search" && !isDemotedCancelled(item, query),
    out,
  );
  return out;
}

function projectToMention(p: {
  id: string;
  title: string;
  description?: string | null;
  icon?: string | null;
  status?: ProjectStatus;
  archived_at?: string | null;
}): MentionItem {
  return {
    id: p.id,
    label: p.title,
    type: "project" as const,
    description: p.description ?? undefined,
    icon: p.icon ?? null,
    projectStatus: p.status,
    projectArchived: !!p.archived_at,
  };
}

/**
 * Docs a mention query offers: title matches (substring or pinyin), or the most
 * recently updated docs before anything is typed. Untitled docs and private
 * docs are skipped — private drafts should not be suggested into shared
 * issues or team docs.
 */
export function matchDocMentions(
  docs: readonly Pick<DocSummary, "id" | "title" | "updatedAt" | "visibility">[],
  query: string,
  options?: {
    recency?: Record<string, number>;
    recentDocIds?: ReadonlySet<string>;
  },
): MentionItem[] {
  const q = query.trim().toLowerCase();
  const titled = docs.filter(
    (d) => d.title.trim() !== "" && d.visibility !== "private",
  );
  const picked = q
    ? titled
        .filter((d) => d.title.toLowerCase().includes(q) || matchesPinyin(d.title, q))
        .map((d) => ({
          doc: d,
          score: withRecentVisitBonus(
            scoreText(d.title, q),
            options?.recentDocIds?.has(d.id) ?? false,
          ),
          mentionedAt: options?.recency?.[`doc:${d.id}`] ?? 0,
        }))
        .sort(
          (a, b) =>
            b.score - a.score ||
            b.mentionedAt - a.mentionedAt ||
            b.doc.updatedAt.localeCompare(a.doc.updatedAt),
        )
        .slice(0, MATCHED_DOC_ITEMS)
        .map((entry) => entry.doc)
    : [...titled]
        .sort((a, b) => b.updatedAt.localeCompare(a.updatedAt))
        .slice(0, RECENT_DOC_ITEMS);
  return picked.map((d) => ({ id: d.id, label: d.title, type: "doc" as const }));
}

/**
 * True when the `@` at `pos` starts a token instead of continuing one.
 *
 * The rule itself — which characters make an `@` part of the word it follows,
 * and why CJK needs the exception — lives in @multica/core/markdown, shared
 * with the mobile composer so the two clients cannot drift apart.
 */
function isMentionBoundary(doc: ProseMirrorNode, pos: number): boolean {
  if (pos <= 0) return true;
  // Two units wide, so a code point outside the BMP arrives whole; one would
  // hand back a lone surrogate. Across a block boundary this is the separator,
  // which is not a word character either.
  return isMentionBoundaryAfter(doc.textBetween(Math.max(0, pos - 2), pos, "\n", "\n"));
}

function matchesMentionQuery(item: MentionItem, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (!q) return true;
  return (
    item.label.toLowerCase().includes(q) ||
    item.description?.toLowerCase().includes(q) === true ||
    matchesPinyin(item.label, q) ||
    (item.description ? matchesPinyin(item.description, q) : false)
  );
}

interface MentionSuggestionOptions {
  mode?: "default" | "context";
  getContextItems?: () => MentionItem[];
  /** Leave guests out of the member list, where the mention leads somewhere they cannot open. */
  hideGuests?: boolean;
  /** Leave squads out, where a squad cannot be asked (doc discussions). */
  hideSquads?: boolean;
}

/**
 * Editors whose current `#` was inserted by the `@Role` pick (M-660), not
 * typed by the user. Only that `#` may be removed when the tier picker is
 * dismissed — a `#` the user typed is their own text and stays.
 */
const autoTierTriggerEditors = new WeakSet<Editor>();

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

export function createMentionSuggestion(
  qc: QueryClient,
  options: MentionSuggestionOptions = {},
): Omit<
  SuggestionOptions<MentionItem>,
  "editor"
> {
  // The explicit key is passed into Tiptap Suggestion and reused by the
  // shared popup controller when it dispatches exitSuggestion(view, pluginKey).
  const pluginKey = new PluginKey("mentionSuggestion");

  function buildSyncItems(query: string): MentionItem[] {
    // Read workspace id imperatively because this runs in TipTap factory scope
    // (outside React render). getCurrentWsId() is the non-React singleton set
    // by the URL-driven workspace layout.
    const wsId = getCurrentWsId();
    if (!wsId) return [];

    const members: MemberWithUser[] = qc.getQueryData(workspaceKeys.members(wsId)) ?? [];
    const agents: Agent[] = qc.getQueryData(workspaceKeys.agents(wsId)) ?? [];
    const squads: Squad[] = qc.getQueryData(workspaceKeys.squads(wsId)) ?? [];
    const listQueries = qc.getQueriesData<ListIssuesCache>({ queryKey: issueKeys.list(wsId) });
    const cachedResponse = listQueries[0]?.[1];
    const cachedIssues: Issue[] = cachedResponse ? flattenIssueBuckets(cachedResponse) : [];

    // Read current user identity imperatively — this factory runs outside
    // React render so we can't useAuthStore() as a hook here. The Proxy in
    // packages/core/auth/index.ts forwards `.getState()` to the registered
    // store. Used to gate personal agents in the @mention list so members
    // don't see (or auto-complete) agents they couldn't assign anyway.
    const userId = useAuthStore.getState().user?.id ?? null;
    const myRole =
      members.find((m) => m.user_id === userId)?.role ?? null;
    // A guest (MUL-9420) mentions people only: the server refuses agent and
    // squad mentions from it, and it does not page the whole workspace.
    const guest = myRole === "guest";

    const q = query.toLowerCase();

    const allItem: MentionItem[] =
      !guest && ("all members".includes(q) || "all".includes(q))
        ? [{ id: "all", label: "All members", type: "all" as const }]
        : [];

    const memberItems: MentionItem[] = members
      .filter((m) => !(options.hideGuests && m.role === "guest"))
      .filter((m) => m.name.toLowerCase().includes(q) || matchesPinyin(m.name, q))
      .map((m) => ({
        id: m.user_id,
        label: m.name,
        type: "member" as const,
      }));

    // Roles (M-499 slice 4) stay `type: "agent"` rows: the mention node,
    // `mention://agent/<uuid>` serialization and `#tier` suffix path are
    // identical for Roles and Agents. Only the badge differs. Roles are
    // model-free so they skip the runtime-bound gate (backend M-510
    // exemption); permission still gates the row. Flag off = `isRole`
    // never set, rows byte-identical to today.
    const roleTypeEnabled = featureFlagEnabled(
      configStore.getState().featureFlags,
      AGENT_ROLE_TYPE_FLAG,
    );
    const agentItems: MentionItem[] = agents
      .filter(
        (a) =>
          !guest &&
          !a.archived_at &&
          (a.name.toLowerCase().includes(q) || matchesPinyin(a.name, q)) &&
          canAssignAgentToIssue(a, { userId, role: myRole }).allowed,
      )
      .map((a) => {
        const roleRow = roleTypeEnabled && a.subtype === "role";
        return {
          id: a.id,
          label: a.name,
          type: "agent" as const,
          disabledReason:
            roleRow || isAgentRuntimeBound(a)
              ? undefined
              : ("agent_runtime_required" as const),
          ...(roleRow ? { isRole: true as const } : {}),
        };
      });
    const activeAgentRuntimeBinding = new Map(
      agents
        .filter((agent) => !agent.archived_at)
        .map((agent) => [agent.id, isAgentRuntimeBound(agent)]),
    );

    const squadItems: MentionItem[] = squads
      .filter(
        (s) =>
          !guest &&
          !options.hideSquads &&
          !s.archived_at &&
          (s.name.toLowerCase().includes(q) || matchesPinyin(s.name, q)),
      )
      .map((s) => ({
        id: s.id,
        label: s.name,
        type: "squad" as const,
        disabledReason:
          activeAgentRuntimeBinding.get(s.leader_id) === false
            ? ("agent_runtime_required" as const)
            : undefined,
      }));

    // Agents/squads and human members are ranked by per-device recency within
    // their own pools (with runnable agents/squads ahead of unbound ones on
    // tied recency). MentionList surfaces top recent actors across both pools
    // in a deduplicated Recent section on empty queries (MUL-11155).
    const recency = getRecencyMap(wsId);
    const rankedAiItems = sortUserItemsByRecency(
      [...agentItems, ...squadItems],
      recency,
      { runnableFirst: true },
    );
    const rankedMemberItems = sortUserItemsByRecency(memberItems, recency);

    // Cached issues give an instant first paint; MentionList places ranked
    // searchIssues results ahead of these once they arrive. Sort the cache
    // snapshot by match relevance + semantic activity so even the first paint
    // is not in arbitrary board-position order.
    const trimmedQ = q.trim();
    const issueItems: MentionItem[] = cachedIssues
      .filter(
        (i) =>
          !trimmedQ ||
          i.identifier.toLowerCase().includes(trimmedQ) ||
          i.title.toLowerCase().includes(trimmedQ) ||
          matchesPinyin(i.title, trimmedQ),
      )
      .sort((a, b) => {
        if (trimmedQ) {
          const directDiff =
            Number(isIssueDirectHit(b, trimmedQ)) - Number(isIssueDirectHit(a, trimmedQ));
          if (directDiff !== 0) return directDiff;
          const scoreDiff = scoreText(b.title, trimmedQ) - scoreText(a.title, trimmedQ);
          if (scoreDiff !== 0) return scoreDiff;
        }
        const aTime = a.last_activity_at ?? a.updated_at ?? "";
        const bTime = b.last_activity_at ?? b.updated_at ?? "";
        return bTime.localeCompare(aTime);
      })
      .map(issueToMention);

    // Archived projects are left to the server search, which ranks them last.
    const cachedProjects =
      qc.getQueryData<ListProjectsResponse>(projectKeys.list(wsId))?.projects ?? [];
    const projectItems: MentionItem[] = cachedProjects
      .filter(
        (p) =>
          !p.archived_at &&
          (p.title.toLowerCase().includes(q) || matchesPinyin(p.title, q)),
      )
      .map(projectToMention);

    // Docs come from the workspace doc tree. A session that has not opened
    // Docs yet loads it on this first `@`; docs join from the next keystroke.
    const docTree = qc.getQueryData<DocTree>(docKeys.tree(wsId));
    if (!docTree) void qc.prefetchQuery(docTreeOptions(wsId));
    const recentDocIds = getRecentDocIdSet(wsId);
    const docItems = matchDocMentions(docTree?.docs ?? [], query, { recency, recentDocIds });

    return [...allItem, ...rankedAiItems, ...rankedMemberItems, ...docItems, ...projectItems, ...issueItems];
  }

  // Adds the cached docs matching `query` that `items` (computed at the last
  // keystroke) predates. Selection survives: MentionList pins it by identity.
  function withCachedDocs(items: MentionItem[], query: string): MentionItem[] {
    const wsId = getCurrentWsId();
    const docTree = wsId ? qc.getQueryData<DocTree>(docKeys.tree(wsId)) : undefined;
    if (!docTree) return items;
    const listed = new Set(items.filter((item) => item.type === "doc").map((item) => item.id));
    const fresh = matchDocMentions(docTree.docs, query, {
      recency: getRecencyMap(wsId!),
      recentDocIds: getRecentDocIdSet(wsId!),
    }).filter((doc) => !listed.has(doc.id));
    return fresh.length > 0 ? [...items, ...fresh] : items;
  }

  /** The Role's tier key when `item` targets an Agent-Role with one. */
  function roleTierKey(item: MentionItem): string | null {
    if (!item.isRole) return null;
    const wsId = getCurrentWsId();
    if (!wsId) return null;
    const agents = (qc.getQueryData(workspaceKeys.agents(wsId)) ?? []) as Agent[];
    return agents.find((agent) => agent.id === item.id)?.tier_role || null;
  }

  /** Tiptap's default insert: the mention pill followed by one space. */
  function insertPlainMention(editor: Editor, range: { from: number; to: number }, item: MentionItem) {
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
  function insertRoleWithTierPick(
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

  return {
    pluginKey,
    allowSpaces: true,
    // The boundary rule is isMentionBoundary's, not Tiptap's default of "a
    // half-width space and nothing else" (see the note there).
    allowedPrefixes: null,
    // Only open over an `@` the user actually typed. Tiptap matches on document
    // content alone, so without this a pasted, dropped, undone or server-loaded
    // `@` opens the picker just as readily (MUL-5429).
    shouldShow: ({ editor, range, transaction }) =>
      isTriggerArmedAt(editor, range.from) &&
      isMentionBoundary(transaction.doc, range.from),
    items: ({ query }) => {
      if (options.mode === "context") {
        const normalizedQuery = query.trim();
        const contextItems = (options.getContextItems?.() ?? []).filter((item) => matchesMentionQuery(item, query));
        if (!normalizedQuery) return contextItems;
        return mergeMentionItems(contextItems, buildSyncItems(query));
      }
      return buildSyncItems(query);
    },

    // M-660: Roles open the tier picker on selection. Plain Agents, members,
    // squads and presets keep Tiptap's direct insert (decision 01a22183); a
    // Role with no tier table has nothing to pick and inserts plainly too.
    command: ({ editor, range, props }) => {
      const tierRole = roleTierKey(props);
      if (tierRole) insertRoleWithTierPick(editor, range, props, tierRole);
      else insertPlainMention(editor, range, props);
    },

    render: createSuggestionPopupRender<MentionItem, MentionItem, MentionListRef, MentionListProps>({
      pluginKey,
      component: MentionList,
      // The doc tree may still be loading when `@` opens the menu (see
      // buildSyncItems); re-render the open menu once it lands so the docs
      // appear without another keystroke.
      subscribe: (refresh) => {
        const wsId = getCurrentWsId();
        const cache = qc.getQueryCache?.();
        if (!wsId || !cache) return () => {};
        const treeKey = JSON.stringify(docKeys.tree(wsId));
        return cache.subscribe((event) => {
          if (event.type === "updated" && JSON.stringify(event.query.queryKey) === treeKey) refresh();
        });
      },
      getProps: (props) => ({
        items: withCachedDocs(props.items, props.query),
        query: props.query,
        command: props.command,
        contextSearch: options.mode === "context",
      }),
      onKeyDown: (ref, props) => ref?.onKeyDown(props) ?? false,
    }),
  };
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
    const { t } = useT("editor");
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
        aria-label={t(($) => $.mention.tier_list_label)}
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
              <span className="font-medium">{t(($) => $.mention.tier_auto)}</span>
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
                  ? t(($) => $.mention.tier_owner_only)
                  : t(($) => $.mention.tier_disabled)}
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
