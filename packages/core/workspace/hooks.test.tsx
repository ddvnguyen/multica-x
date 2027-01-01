/**
 * @vitest-environment jsdom
 */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { setApiInstance } from "../api";
import type { ApiClient } from "../api/client";
import type { Workspace } from "../types";
import { workspaceKeys } from "./queries";
import { buildActorNameResolver, useActorName, useWorkspaceList } from "./hooks";

// useActorName reads the current workspace from the core WorkspaceId provider;
// the directory-name resolution under test does not depend on the real id.
vi.mock("../hooks", () => ({
  useWorkspaceId: () => "ws-1",
}));

function createWrapper(qc: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={qc}>{children}</QueryClientProvider>;
  };
}

function makeWorkspace(slug: string): Workspace {
  return {
    id: `id-${slug}`,
    name: slug,
    slug,
    description: null,
    context: null,
    settings: {},
    repos: [],
    issue_prefix: slug.toUpperCase(),
    avatar_url: null,
    created_at: "",
    updated_at: "",
  };
}

describe("useWorkspaceList", () => {
  let qc: QueryClient;

  beforeEach(() => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    qc.clear();
    vi.restoreAllMocks();
  });

  it("does not treat an initial request failure as an authoritative empty list", async () => {
    setApiInstance({
      listWorkspaces: () => Promise.reject(new Error("temporarily unavailable")),
    } as unknown as ApiClient);

    const { result } = renderHook(() => useWorkspaceList(), {
      wrapper: createWrapper(qc),
    });

    await waitFor(() => expect(result.current.unavailable).toBe(true));
    expect(result.current.ready).toBe(false);
    expect(result.current.workspaces).toEqual([]);
  });

  it("keeps cached data authoritative when a background refetch fails", async () => {
    const cached = [makeWorkspace("acme")];
    qc.setQueryData(workspaceKeys.list(), cached);
    setApiInstance({
      listWorkspaces: () => Promise.reject(new Error("temporarily unavailable")),
    } as unknown as ApiClient);

    const { result } = renderHook(() => useWorkspaceList(), {
      wrapper: createWrapper(qc),
    });

    await act(async () => {
      await result.current.refetch();
    });

    expect(result.current.ready).toBe(true);
    expect(result.current.unavailable).toBe(false);
    expect(result.current.workspaces).toEqual(cached);
  });
});

describe("useActorName", () => {
  let qc: QueryClient;

  beforeEach(() => {
    qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    qc.clear();
    vi.restoreAllMocks();
  });

  // MUL-4985 regression: while the member/agent/squad directory queries are
  // still loading, `data` is undefined. A `= []` default allocated a fresh
  // array every render, so `getActorName` (memoized on those arrays) changed
  // identity on every render. Consumers that list `getActorName` in their own
  // memo deps (BoardView's `groups`, SwimLaneView's `laneGroups`) then churned
  // a new value each render and spun the column-resync effect without end —
  // an infinite re-render that react-virtuoso escalated into "Maximum update
  // depth exceeded" on the Issues route. The fix shares one stable empty
  // reference for the loading snapshot, so `getActorName` must be stable
  // across re-renders while the directories are unresolved.
  it("returns a referentially stable getActorName across renders during cold load", () => {
    // Directory endpoints never resolve → the queries stay pending, so the
    // hook renders repeatedly with undefined directory data (the cold-load
    // state that used to loop).
    const pending = () => new Promise<never>(() => {});
    setApiInstance({
      listMembers: pending,
      listAgents: pending,
      listSquads: pending,
    } as unknown as ApiClient);

    const { result, rerender } = renderHook(() => useActorName(), {
      wrapper: createWrapper(qc),
    });

    const first = result.current.getActorName;
    rerender();
    const second = result.current.getActorName;
    rerender();
    const third = result.current.getActorName;

    expect(second).toBe(first);
    expect(third).toBe(first);
    // A stable resolver over an empty directory still resolves gracefully.
    expect(first("member", "user-1")).toBe("Unknown");
    expect(result.current.hasActor("member", "user-1")).toBeUndefined();
  });

  it("resolves names once the directories are loaded", () => {
    // Seed the caches directly so the hook reads resolved directories on its
    // first render — this guards that stabilizing the loading default did not
    // break name resolution when data IS present.
    const members = [{ user_id: "user-1", name: "Ada", avatar_url: null }];
    const agents = [{ id: "agent-1", name: "Walt", avatar_url: null }];
    const squads = [{ id: "squad-1", name: "Core", avatar_url: null }];
    setApiInstance({
      getBaseUrl: () => "https://api.example.com",
      listMembers: () => Promise.resolve(members),
      listAgents: () => Promise.resolve(agents),
      listSquads: () => Promise.resolve(squads),
    } as unknown as ApiClient);
    qc.setQueryData(workspaceKeys.members("ws-1"), members);
    qc.setQueryData(workspaceKeys.agents("ws-1"), agents);
    qc.setQueryData(workspaceKeys.squads("ws-1"), squads);

    const { result } = renderHook(() => useActorName(), {
      wrapper: createWrapper(qc),
    });

    expect(result.current.getActorName("member", "user-1")).toBe("Ada");
    expect(result.current.getActorName("agent", "agent-1")).toBe("Walt");
    expect(result.current.getActorName("squad", "squad-1")).toBe("Core");
    expect(result.current.hasActor("member", "user-1")).toBe(true);
    expect(result.current.hasActor("member", "departed-user")).toBe(false);
  });

  it("builds one cached WeakMap index per directory array reference across consumers", async () => {
    let memberKeyReads = 0;
    let agentKeyReads = 0;
    let squadKeyReads = 0;
    let pluginKeyReads = 0;

    const makeMembers = (id: string, name: string) => [
      {
        get user_id() {
          memberKeyReads += 1;
          return id;
        },
        name,
        avatar_url: `https://cdn.example.com/${id}.png`,
      },
    ];
    const makeAgents = (id: string, name: string) => [
      {
        get id() {
          agentKeyReads += 1;
          return id;
        },
        name,
        avatar_url: `https://cdn.example.com/${id}.png`,
      },
    ];
    const makeSquads = (id: string, name: string) => [
      {
        get id() {
          squadKeyReads += 1;
          return id;
        },
        name,
        avatar_url: null,
      },
    ];
    const makePlugins = (id: string, name: string) => [
      {
        get id() {
          pluginKeyReads += 1;
          return id;
        },
        name,
      },
    ];

    const members = makeMembers("user-1", "Ada");
    const agents = makeAgents("agent-1", "Walt");
    const squads = makeSquads("squad-1", "Core");
    const plugins = makePlugins("plugin-1", "GitHub");

    const cacheClient = new QueryClient({
      defaultOptions: {
        queries: { retry: false, staleTime: Infinity, structuralSharing: false },
      },
    });
    setApiInstance({
      getBaseUrl: () => "https://api.example.com",
      listMembers: () => Promise.resolve(members),
      listAgents: () => Promise.resolve(agents),
      listSquads: () => Promise.resolve(squads),
    } as unknown as ApiClient);
    cacheClient.setQueryData(workspaceKeys.members("ws-1"), members);
    cacheClient.setQueryData(workspaceKeys.agents("ws-1"), agents);
    cacheClient.setQueryData(workspaceKeys.squads("ws-1"), squads);
    cacheClient.setQueryData(["plugins", "installations", "ws-1"], { plugins });

    // Mount two independent consumers sharing the exact same array references.
    const first = renderHook(() => useActorName(), { wrapper: createWrapper(cacheClient) });
    const second = renderHook(() => useActorName(), { wrapper: createWrapper(cacheClient) });

    // Also reuse the same arrays directly via buildActorNameResolver.
    const resolver = buildActorNameResolver({ members, agents, squads, plugins });

    expect(first.result.current.getMemberName("user-1")).toBe("Ada");
    expect(first.result.current.getAgentName("agent-1")).toBe("Walt");
    expect(first.result.current.getSquadName("squad-1")).toBe("Core");
    expect(first.result.current.getActorName("member", "user-1")).toBe("Ada");
    expect(first.result.current.getActorName("agent", "agent-1")).toBe("Walt");
    expect(first.result.current.getActorName("squad", "squad-1")).toBe("Core");
    expect(first.result.current.getActorName("system", "sys")).toBe("Multica");
    expect(first.result.current.getActorAvatarUrl("member", "user-1")).toBe("https://cdn.example.com/user-1.png");
    expect(first.result.current.getActorAvatarUrl("agent", "agent-1")).toBe("https://cdn.example.com/agent-1.png");
    expect(first.result.current.getActorAvatarUrl("squad", "squad-1")).toBeNull();
    expect(first.result.current.getActorAvatarUrl("system", "sys")).toBeNull();
    expect(first.result.current.hasActor("member", "user-1")).toBe(true);
    expect(first.result.current.hasActor("agent", "agent-1")).toBe(true);
    expect(first.result.current.hasActor("agent", "missing")).toBe(false);
    expect(first.result.current.hasActor("squad", "squad-1")).toBe(true);
    expect(first.result.current.hasActor("squad", "missing")).toBe(false);
    expect(first.result.current.hasActor("system", "sys")).toBe(true);
    expect(first.result.current.hasActor("other", "x")).toBe(false);
    expect(second.result.current.getActorName("member", "user-1")).toBe("Ada");
    expect(resolver("plugin", "plugin-1")).toBe("GitHub");

    // Each directory array was scanned exactly once to populate its WeakMap entry.
    expect(memberKeyReads).toBe(1);
    expect(agentKeyReads).toBe(1);
    expect(squadKeyReads).toBe(1);
    expect(pluginKeyReads).toBe(1);

    // A new array reference builds a fresh index exactly once.
    const nextMembers = makeMembers("user-2", "Grace");
    act(() => {
      cacheClient.setQueryData(workspaceKeys.members("ws-1"), nextMembers);
    });
    await waitFor(() => {
      expect(first.result.current.getMemberName("user-2")).toBe("Grace");
      expect(second.result.current.getMemberName("user-1")).toBe("Unknown");
    });
    expect(memberKeyReads).toBe(2);
    expect(agentKeyReads).toBe(1);
    expect(squadKeyReads).toBe(1);
    cacheClient.clear();
  });

  it("preserves undefined hasActor semantics while directories are unloaded", () => {
    const pending = () => new Promise<never>(() => {});
    setApiInstance({
      listMembers: pending,
      listAgents: pending,
      listSquads: pending,
    } as unknown as ApiClient);

    const { result } = renderHook(() => useActorName(), {
      wrapper: createWrapper(qc),
    });

    expect(result.current.hasActor("member", "user-1")).toBeUndefined();
    expect(result.current.hasActor("agent", "agent-1")).toBeUndefined();
    expect(result.current.hasActor("squad", "squad-1")).toBeUndefined();
    expect(result.current.hasActor("plugin", "plugin-1")).toBeUndefined();
    expect(result.current.hasActor("system", "sys")).toBe(true);
    expect(result.current.hasActor("unknown", "x")).toBe(false);
    expect(result.current.getMemberName("user-1")).toBe("Unknown");
    expect(result.current.getAgentName("agent-1")).toBe("Unknown Agent");
    expect(result.current.getSquadName("squad-1")).toBe("Unknown Squad");
  });
});
