"use client";

import { useCallback, useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import type { Agent, MemberWithUser, Squad, Workspace } from "../types";
import { useWorkspaceId } from "../hooks";
import {
  memberListOptions,
  agentListOptions,
  squadListOptions,
  workspaceListOptions,
} from "./queries";
import { resolvePublicFileUrl } from "./avatar-url";
import { useFeatureEnabled } from "../config";
import { PLUGINS_V1_FLAG } from "../feature-flags";
import { pluginInstallationsOptions } from "../plugins";

// Stable empties for the still-loading directory queries. A fresh `= []`
// default allocates a new array on every render while `data` is undefined,
// which makes `useMemo(..., [members, agents, squads])` recompute
// `getActorName` on every render during cold load. Consumers that list
// `getActorName` in their own memo deps (BoardView's `groups`, SwimLaneView's
// `laneGroups`) then churn a fresh value each render, and the board/list
// column resync `useEffect(setColumns, [groups])` re-fires without end — an
// infinite re-render that react-virtuoso turns into "Maximum update depth
// exceeded" on the Issues route (MUL-4985). Sharing one reference keeps the
// loading snapshot referentially stable.
const EMPTY_MEMBERS: MemberWithUser[] = [];
const EMPTY_AGENTS: Agent[] = [];
const EMPTY_SQUADS: Squad[] = [];
const EMPTY_PLUGINS: { id: string; name: string }[] = [];
const EMPTY_WORKSPACES: Workspace[] = [];

type ActorIndexEntry = { name: string; avatar_url?: string | null };
type PluginIndexEntry = { name: string };
type MemberIndexSource = readonly { user_id: string; name: string; avatar_url?: string | null }[];
type NamedActorIndexSource = readonly { id: string; name: string; avatar_url?: string | null }[];
type PluginIndexSource = readonly { id: string; name: string }[];

const memberIndexCache = new WeakMap<MemberIndexSource, Map<string, ActorIndexEntry>>();
const agentIndexCache = new WeakMap<NamedActorIndexSource, Map<string, ActorIndexEntry>>();
const squadIndexCache = new WeakMap<NamedActorIndexSource, Map<string, ActorIndexEntry>>();
const pluginIndexCache = new WeakMap<PluginIndexSource, Map<string, PluginIndexEntry>>();

function getMemberIndex(members: MemberIndexSource): Map<string, ActorIndexEntry> {
  let index = memberIndexCache.get(members);
  if (!index) {
    index = new Map();
    for (const m of members) {
      index.set(m.user_id, { name: m.name, avatar_url: m.avatar_url });
    }
    memberIndexCache.set(members, index);
  }
  return index;
}

function getAgentIndex(agents: NamedActorIndexSource): Map<string, ActorIndexEntry> {
  let index = agentIndexCache.get(agents);
  if (!index) {
    index = new Map();
    for (const a of agents) {
      index.set(a.id, { name: a.name, avatar_url: a.avatar_url });
    }
    agentIndexCache.set(agents, index);
  }
  return index;
}

function getSquadIndex(squads: NamedActorIndexSource): Map<string, ActorIndexEntry> {
  let index = squadIndexCache.get(squads);
  if (!index) {
    index = new Map();
    for (const s of squads) {
      index.set(s.id, { name: s.name, avatar_url: s.avatar_url });
    }
    squadIndexCache.set(squads, index);
  }
  return index;
}

function getPluginIndex(plugins: PluginIndexSource): Map<string, PluginIndexEntry> {
  let index = pluginIndexCache.get(plugins);
  if (!index) {
    index = new Map();
    for (const p of plugins) {
      index.set(p.id, { name: p.name });
    }
    pluginIndexCache.set(plugins, index);
  }
  return index;
}

/**
 * Shared authoritative-state contract for the workspace list.
 *
 * TanStack Query's `isFetched` also becomes true after an initial failure, so
 * it cannot distinguish "the account has no workspaces" from "the first
 * request failed before any list arrived". Data presence can: a successful
 * empty response is `[]`, while an initial failure remains `undefined`.
 * Background failures retain cached data and therefore remain ready.
 */
export function useWorkspaceList({ enabled = true }: { enabled?: boolean } = {}) {
  const query = useQuery({
    ...workspaceListOptions(),
    enabled,
  });
  const ready = query.data !== undefined;

  return {
    workspaces: query.data ?? EMPTY_WORKSPACES,
    ready,
    unavailable: enabled && !ready && query.isLoadingError,
    isFetching: query.isFetching,
    refetch: query.refetch,
  };
}

/**
 * Pure actor-name resolution over explicit directory snapshots. Async flows
 * (e.g. CSV export) must resolve names from directories they have awaited
 * themselves — a hook-bound getActorName closes over whatever the queries
 * held at render time, silently naming everyone "Unknown*" while the
 * directories are still loading.
 */
export function buildActorNameResolver(directories: {
  members: readonly { user_id: string; name: string }[];
  agents: readonly { id: string; name: string }[];
  squads: readonly { id: string; name: string }[];
  /**
   * Installed plugins. Optional because most callers have no reason to load
   * them, and an event-written row then falls back to a generic "Plugin" —
   * vague, but not wrong the way "System" would be.
   */
  plugins?: readonly { id: string; name: string }[];
}) {
  const memberIndex = getMemberIndex(directories.members);
  const agentIndex = getAgentIndex(directories.agents);
  const squadIndex = getSquadIndex(directories.squads);
  const pluginIndex = getPluginIndex(directories.plugins ?? EMPTY_PLUGINS);
  return (type: string, id: string) => {
    if (type === "member") return memberIndex.get(id)?.name ?? "Unknown";
    if (type === "agent") return agentIndex.get(id)?.name ?? "Unknown Agent";
    if (type === "squad") return squadIndex.get(id)?.name ?? "Unknown Squad";
    // An event-triggered hook writes as the installation itself: there is no
    // person behind it, and borrowing the last member who touched the issue
    // would be a lie the audit trail cannot undo. An id that no longer
    // resolves means the plugin was uninstalled — the row stays readable.
    if (type === "plugin") return pluginIndex.get(id)?.name ?? "Plugin";
    if (type === "system") return "Multica";
    return "System";
  };
}

export function useActorName() {
  const wsId = useWorkspaceId();
  const { data: memberData, isLoading: memberLoading } = useQuery(memberListOptions(wsId));
  const { data: agentData, isLoading: agentLoading } = useQuery(agentListOptions(wsId));
  const { data: squadData, isLoading: squadLoading } = useQuery(squadListOptions(wsId));
  const members = memberData ?? EMPTY_MEMBERS;
  const agents = agentData ?? EMPTY_AGENTS;
  const squads = squadData ?? EMPTY_SQUADS;
  // Only for naming a plugin-authored row. Gated on the flag so a workspace
  // without plugins does not fetch a list it can never render an author from.
  const pluginsEnabled = useFeatureEnabled(PLUGINS_V1_FLAG, false);
  const { data: pluginData, isLoading: pluginLoading } = useQuery({
    ...pluginInstallationsOptions(wsId),
    enabled: pluginsEnabled && wsId.length > 0,
  });
  const plugins = pluginData?.plugins ?? EMPTY_PLUGINS;

  const memberIndex = useMemo(() => getMemberIndex(members), [members]);
  const agentIndex = useMemo(() => getAgentIndex(agents), [agents]);
  const squadIndex = useMemo(() => getSquadIndex(squads), [squads]);
  const pluginIndex = useMemo(() => getPluginIndex(plugins), [plugins]);

  const getMemberName = useCallback(
    (userId: string) => memberIndex.get(userId)?.name ?? "Unknown",
    [memberIndex],
  );

  const getAgentName = useCallback(
    (agentId: string) => agentIndex.get(agentId)?.name ?? "Unknown Agent",
    [agentIndex],
  );

  const getSquadName = useCallback(
    (squadId: string) => squadIndex.get(squadId)?.name ?? "Unknown Squad",
    [squadIndex],
  );

  const getActorName = useMemo(
    () => buildActorNameResolver({ members, agents, squads, plugins }),
    [agents, members, plugins, squads],
  );

  const getActorInitials = useCallback(
    (type: string, id: string, nameOverride?: string) => {
      const name = nameOverride ?? getActorName(type, id);
      return name
        .split(" ")
        .map((w) => w[0])
        .join("")
        .toUpperCase()
        .slice(0, 2);
    },
    [getActorName],
  );

  const getActorAvatarUrl = useCallback(
    (type: string, id: string): string | null => {
      if (type === "member") return resolvePublicFileUrl(memberIndex.get(id)?.avatar_url);
      if (type === "agent") return resolvePublicFileUrl(agentIndex.get(id)?.avatar_url);
      if (type === "squad") return resolvePublicFileUrl(squadIndex.get(id)?.avatar_url);
      return null;
    },
    [agentIndex, memberIndex, squadIndex],
  );

  const isActorLoading = useCallback((type: string) => {
    if (type === "member") return memberLoading;
    if (type === "agent") return agentLoading;
    if (type === "squad") return squadLoading;
    return type === "plugin" && pluginLoading;
  }, [agentLoading, memberLoading, pluginLoading, squadLoading]);

  const hasActor = useCallback(
    (type: string, id: string): boolean | undefined => {
      // undefined means the relevant directory has not produced an
      // authoritative snapshot yet; it must not be treated as a missing actor.
      if (type === "member") {
        return memberData === undefined ? undefined : memberIndex.has(id);
      }
      if (type === "agent") {
        return agentData === undefined ? undefined : agentIndex.has(id);
      }
      if (type === "squad") {
        return squadData === undefined ? undefined : squadIndex.has(id);
      }
      if (type === "plugin") {
        return pluginData === undefined ? undefined : pluginIndex.has(id);
      }
      return type === "system";
    },
    [agentData, agentIndex, memberData, memberIndex, pluginData, pluginIndex, squadData, squadIndex],
  );

  return useMemo(
    () => ({
      getMemberName,
      getAgentName,
      getSquadName,
      getActorName,
      getActorInitials,
      getActorAvatarUrl,
      hasActor,
      isActorLoading,
    }),
    [
      getActorAvatarUrl,
      getActorInitials,
      getActorName,
      getAgentName,
      getMemberName,
      getSquadName,
      hasActor,
      isActorLoading,
    ],
  );
}
