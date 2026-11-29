import { QueryClient } from "@tanstack/react-query";
import { describe, expect, it, vi } from "vitest";
import { getCurrentWsId } from "@multica/core/platform";
import { buildTierPickItems, createTierPickSuggestion } from "./mention-suggestion";

vi.mock("@multica/core/platform", () => ({
  getCurrentWsId: vi.fn(() => "ws-1"),
}));

vi.mock("@multica/core/config", () => ({
  configStore: { getState: () => ({ featureFlags: { agent_role_type: true } }) },
  featureFlagEnabled: (flags: Record<string, boolean>, key: string) => flags?.[key] ?? false,
}));

vi.mock("@multica/core/feature-flags", () => ({
  AGENT_ROLE_TYPE_FLAG: "agent_role_type",
  DOCS_V1_FLAG: "docs_v1",
}));

vi.mock("./suggestion-trigger-arming", () => ({
  isTriggerArmedAt: () => true,
}));

const AGENTS = [
  { id: "agent-1", name: "Helper", subtype: "agent" },
  { id: "role-1", name: "Reviewer", subtype: "role", tier_role: "engineer" },
  { id: "role-no-tier", name: "Planner", subtype: "role" },
];

// The composer has no Role tier query mounted: `#tier` must fetch it itself.
function fakeQcFetchesRole(tiers: unknown[], roleTiers: unknown[]) {
  let roleCache: unknown[] | undefined;
  const fetchQuery = vi.fn(async () => {
    roleCache = roleTiers;
    return roleTiers;
  });
  const qc = {
    getQueryData: (key: unknown) => {
      if (!Array.isArray(key)) return undefined;
      if (key[key.length - 1] === "agents") return AGENTS;
      if (key[key.length - 2] === "tiers" && key[key.length - 1] !== "tiers") return roleCache;
      if (key[key.length - 1] === "tiers") return tiers;
      return undefined;
    },
    fetchQuery,
    getQueriesData: () => [],
  } as unknown as QueryClient;
  return { qc, fetchQuery };
}

function editorWithMention(agentId: string, label: string) {
  const mentionNode = { type: { name: "mention" }, attrs: { type: "agent", label, id: agentId } };
  return {
    state: {
      doc: {
        nodesBetween: (_from: number, _to: number, cb: (node: unknown, pos: number) => void) => {
          cb(mentionNode, 10);
        },
      },
      selection: { from: 12 },
      tr: { setNodeMarkup: vi.fn().mockReturnThis(), delete: vi.fn().mockReturnThis() },
    },
    view: { dispatch: () => {} },
    chain: () => ({ focus: () => ({ run: () => {} }) }),
  };
}

function fakeQc(tiers: unknown[], roleTiers: unknown[] = []): QueryClient {
  return {
    getQueryData: (key: unknown) => {
      if (!Array.isArray(key)) return undefined;
      if (key[key.length - 1] === "agents") return AGENTS;
      if (key[key.length - 2] === "tiers" && key[key.length - 1] !== "tiers")
        return roleTiers.length > 0 ? roleTiers : tiers;
      if (key[key.length - 1] === "tiers") return tiers;
      return undefined;
    },
    getQueriesData: () => [],
  } as unknown as QueryClient;
}

// A QueryClient whose Role-scoped tier query has not resolved yet: the
// unscoped cache is warm, but ["workspaces", wsId, "tiers", role] is absent.
function fakeQcRoleNotLoaded(tiers: unknown[]): QueryClient {
  return {
    getQueryData: (key: unknown) => {
      if (!Array.isArray(key)) return undefined;
      if (key[key.length - 2] === "tiers" && key[key.length - 1] !== "tiers") return undefined;
      if (key[key.length - 1] === "tiers") return tiers;
      return undefined;
    },
    getQueriesData: () => [],
  } as unknown as QueryClient;
}

const TIERS = [
  { id: "tier-a", name: "fast", model: "model-a", enabled: true },
  { id: "tier-b", name: "slow", model: "model-b", enabled: false },
];

// M-359: after an `@agent` pill, typing `#` lists the workspace's tiers for
// the explicit pick. The items come from the already-cached tiers list (no
// server round-trip); disabled tiers are flagged, not dropped.
describe("buildTierPickItems", () => {
  it("returns all tiers on an empty query", () => {
    expect(buildTierPickItems(fakeQc(TIERS), "")).toHaveLength(2);
  });

  it("filters by name", () => {
    const items = buildTierPickItems(fakeQc(TIERS), "fas");
    expect(items.map((t) => t.name)).toEqual(["fast"]);
  });

  it("flags disabled tiers", () => {
    const items = buildTierPickItems(fakeQc(TIERS), "");
    expect(items.find((t) => t.name === "slow")?.disabled).toBe(true);
    expect(items.find((t) => t.name === "fast")?.disabled).toBe(false);
  });

  it("returns nothing without a workspace", () => {
    vi.mocked(getCurrentWsId).mockReturnValueOnce(null);
    expect(buildTierPickItems(fakeQc(TIERS), "")).toEqual([]);
  });
});

describe("createTierPickSuggestion command", () => {
  it("stays hidden after a plain Agent mention", () => {
    const config = createTierPickSuggestion(fakeQc(TIERS));
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Helper", id: "agent-1" },
    };
    const editor = {
      state: {
        doc: {
          nodesBetween: (_from: number, _to: number, cb: (node: unknown, pos: number) => void) => {
            cb(mentionNode, 10);
          },
        },
        tr: {
          setNodeMarkup: vi.fn().mockReturnThis(),
          delete: vi.fn().mockReturnThis(),
        },
      },
      view: { dispatch: () => {} },
      chain: () => ({ focus: () => ({ run: () => {} }) }),
    };
    // Plain Agents never pick tiers — the picker must not open.
    expect(
      config.shouldShow?.({ editor: editor as never, range: { from: 12, to: 12 } } as never),
    ).toBe(false);
  });

  it("rewrites the preceding role mention label to name#tier", () => {
    const config = createTierPickSuggestion(fakeQc(TIERS));
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Reviewer", id: "role-1" },
    };
    const dispatched: unknown[] = [];
    const editor = {
      state: {
        doc: {
          nodesBetween: (_from: number, _to: number, cb: (node: unknown, pos: number) => void) => {
            cb(mentionNode, 10);
          },
        },
        tr: {
          setNodeMarkup: vi.fn().mockReturnThis(),
          delete: vi.fn().mockReturnThis(),
        },
      },
      view: { dispatch: (tr: unknown) => dispatched.push(tr) },
      chain: () => ({ focus: () => ({ run: () => {} }) }),
    };
    // shouldShow passes only directly after a Role mention.
    expect(
      config.shouldShow?.({ editor: editor as never, range: { from: 12, to: 12 } } as never),
    ).toBe(true);
    config.command?.({
      editor: editor as never,
      range: { from: 11, to: 16 },
      props: { id: "tier-a", name: "fast", disabled: false },
    } as never);
    expect(editor.state.tr.setNodeMarkup).toHaveBeenCalledWith(10, undefined, {
      type: "agent",
      label: "Reviewer#fast",
      id: "role-1",
    });
    expect(dispatched).toHaveLength(1);
  });

  it("replaces an existing tier suffix instead of stacking", () => {
    const config = createTierPickSuggestion(fakeQc(TIERS));
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Reviewer#slow", id: "role-1" },
    };
    const editor = {
      state: {
        doc: {
          nodesBetween: (_from: number, _to: number, cb: (node: unknown, pos: number) => void) => {
            cb(mentionNode, 10);
          },
        },
        tr: {
          setNodeMarkup: vi.fn().mockReturnThis(),
          delete: vi.fn().mockReturnThis(),
        },
      },
      view: { dispatch: () => {} },
      chain: () => ({ focus: () => ({ run: () => {} }) }),
    };
    config.command?.({
      editor: editor as never,
      range: { from: 11, to: 16 },
      props: { id: "tier-a", name: "fast", disabled: false },
    } as never);
    expect(editor.state.tr.setNodeMarkup).toHaveBeenCalledWith(10, undefined, {
      type: "agent",
      label: "Reviewer#fast",
      id: "role-1",
    });
  });

  it("reads the role's tier table", () => {
    const items = buildTierPickItems(fakeQc(TIERS, [{ id: "tier-r", name: "role-fast", enabled: true }]), "", "engineer");
    expect(items.map((t) => t.name)).toEqual(["role-fast"]);
  });

  // M-647: while the Role's tier query is pending, an unscoped tier must not
  // leak into the #tier picker — that is how a tier outside the Role gets
  // offered before its list arrives.
  it("offers nothing until the role's tier list has loaded", () => {
    expect(buildTierPickItems(fakeQcRoleNotLoaded(TIERS), "", "engineer")).toEqual([]);
  });

  // M-647 review: the comment composer never mounts modelTiersOptions(role),
  // so the suggestion itself must fetch it before offering anything.
  it("fetches the Role's tier list in the composer before offering items", async () => {
    const ROLE_TIERS = [{ id: "tier-r", name: "role-fast", enabled: true }];
    const { qc, fetchQuery } = fakeQcFetchesRole(TIERS, ROLE_TIERS);
    const config = createTierPickSuggestion(qc);
    const editor = editorWithMention("role-1", "Reviewer");

    const items = await config.items?.({ query: "", editor: editor as never } as never);
    expect(fetchQuery).toHaveBeenCalled();
    expect((items ?? []).map((tier) => tier.name)).toEqual(["role-fast"]);
  });

  // A Role without a tier_role has no tier list at all: no picker, no unscoped
  // fallback, because the server would reject every pick from that list.
  it("offers nothing for a Role without a tier_role", async () => {
    const { qc } = fakeQcFetchesRole(TIERS, [{ id: "tier-r", name: "role-fast", enabled: true }]);
    const config = createTierPickSuggestion(qc);
    const editor = editorWithMention("role-no-tier", "Planner");

    const items = await config.items?.({ query: "", editor: editor as never } as never);
    expect(items ?? []).toEqual([]);
    expect(
      config.shouldShow?.({ editor: editor as never, range: { from: 12, to: 12 } } as never),
    ).toBe(false);
  });
});
