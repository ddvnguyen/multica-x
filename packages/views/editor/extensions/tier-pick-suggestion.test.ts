import { QueryClient } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { getCurrentWsId } from "@multica/core/platform";
import {
  buildTierPickItems,
  createMentionSuggestion,
  createTierPickSuggestion,
  dismissAutoTierTrigger,
} from "./mention-suggestion";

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

// M-660: the picker gates manual-only tiers on the strict workspace owner.
const auth = vi.hoisted(() => ({ state: { user: null as { id: string } | null } }));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: { getState: () => auth.state },
}));

const arming = vi.hoisted(() => ({ armSuggestionTrigger: vi.fn() }));
vi.mock("./suggestion-trigger-arming", () => ({
  isTriggerArmedAt: () => true,
  armSuggestionTrigger: arming.armSuggestionTrigger,
}));

const AGENTS = [
  { id: "agent-1", name: "Helper", subtype: "agent" },
  { id: "role-1", name: "Reviewer", subtype: "role", tier_role: "engineer" },
  { id: "role-no-tier", name: "Planner", subtype: "role" },
];

const MEMBERS = [{ user_id: "user-owner", name: "Owner", role: "owner" }];

const TIERS = [
  { id: "tier-a", name: "fast", model: "legacy-model-a", enabled: true },
  { id: "tier-b", name: "slow", model: "legacy-model-b", enabled: false },
];

function member(overrides: Record<string, unknown>) {
  return {
    tier_id: "tier-a",
    position: 0,
    provider: "openai",
    model: "gpt-5",
    runtime_id: "rt-1",
    provider_slots: 1,
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

interface FakeCache {
  tiers?: unknown[];
  /** Role-scoped tier tables keyed by role, or absent when not loaded. */
  roleTiers?: Record<string, unknown[]>;
  members?: unknown[];
  tierMembers?: Record<string, unknown[]>;
}

function fakeQc(cache: FakeCache = {}): QueryClient {
  return {
    getQueryData: (key: unknown) => {
      if (!Array.isArray(key) || key[0] !== "workspaces") return undefined;
      const rest = key.slice(2);
      if (rest.length === 1) {
        if (rest[0] === "agents") return AGENTS;
        if (rest[0] === "members") return cache.members ?? MEMBERS;
        if (rest[0] === "tiers") return cache.tiers ?? TIERS;
      }
      if (rest.length === 2 && rest[0] === "tiers") {
        return cache.roleTiers?.[rest[1] as string];
      }
      if (rest.length === 3 && rest[0] === "tiers" && rest[2] === "members") {
        return cache.tierMembers?.[rest[1] as string];
      }
      return undefined;
    },
    getQueriesData: () => [],
    prefetchQuery: vi.fn(async () => undefined),
  } as unknown as QueryClient;
}

// The composer has no Role tier query mounted: `#tier` must fetch it itself.
function fakeQcFetchesRole(tiers: unknown[], roleTiers: unknown[]) {
  const cache: FakeCache = { tiers, tierMembers: {} };
  const qc = fakeQc(cache);
  const fetchQuery = vi.fn(async () => {
    cache.roleTiers = { engineer: roleTiers };
    return roleTiers;
  });
  const ensureQueryData = vi.fn(async () => []);
  return {
    qc: Object.assign(qc, { fetchQuery, ensureQueryData }) as QueryClient,
    fetchQuery,
  };
}

// A QueryClient whose Role-scoped tier query has not resolved yet: the
// unscoped cache is warm, but ["workspaces", wsId, "tiers", role] is absent.
function fakeQcRoleNotLoaded(tiers: unknown[]): QueryClient {
  return fakeQc({ tiers });
}

const MENTION_NODE = { type: { name: "mention" }, attrs: { type: "agent", label: "Reviewer", id: "role-1" } };

beforeEach(() => {
  auth.state = { user: null };
  arming.armSuggestionTrigger.mockClear();
  // jsdom has no real selection, and the direct insert collapses it.
  vi.spyOn(window, "getSelection").mockReturnValue({
    collapseToEnd: vi.fn(),
  } as unknown as Selection);
});

function editorWithMention(agentId: string, label: string) {
  const mentionNode = { type: { name: "mention" }, attrs: { type: "agent", label, id: agentId } };
  return {
    state: {
      doc: {
        content: { size: 40 },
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

/**
 * An editor good enough for the insertion + dismissal paths: `textBetween`
 * answers "#" for the trigger range and `after` just past it, which is all
 * `stripTransientTierTrigger` reads.
 */
function editorForFlow({ trigger = "#", after = "" } = {}) {
  const tr = {
    setNodeMarkup: vi.fn().mockReturnThis(),
    delete: vi.fn().mockReturnThis(),
    insertText: vi.fn().mockReturnThis(),
  };
  const insertContentAt = vi.fn().mockReturnValue({ run: vi.fn() });
  const dispatch = vi.fn();
  const editor = {
    state: {
      doc: {
        content: { size: 40 },
        nodesBetween: (_from: number, _to: number, cb: (node: unknown, pos: number) => void) => {
          cb(MENTION_NODE, 10);
        },
        textBetween: (from: number) => (from <= 11 ? trigger : after),
      },
      selection: { from: 12 },
      tr,
    },
    view: {
      dispatch,
      state: { selection: { $to: { nodeAfter: undefined } } },
    },
    chain: () => ({ focus: () => ({ insertContentAt, run: vi.fn() }) }),
  };
  return { editor, tr, dispatch, insertContentAt };
}

// M-359: after an `@agent` pill, typing `#` lists the workspace's tiers for
// the explicit pick. The items come from the already-cached tiers list (no
// server round-trip); disabled tiers are flagged, not dropped.
describe("buildTierPickItems", () => {
  it("returns every tier under a leading Auto row", () => {
    const items = buildTierPickItems(fakeQc(), "");
    expect(items[0]).toMatchObject({ id: "auto", isAuto: true, disabled: false });
    expect(items.filter((t) => !t.isAuto).map((t) => t.name)).toEqual(["fast", "slow"]);
  });

  it("filters tiers by name but keeps Auto", () => {
    const items = buildTierPickItems(fakeQc(), "fas");
    expect(items.map((t) => t.name)).toEqual(["", "fast"]);
  });

  it("flags disabled tiers", () => {
    const items = buildTierPickItems(fakeQc(), "");
    expect(items.find((t) => t.name === "slow")?.disabled).toBe(true);
    expect(items.find((t) => t.name === "slow")?.disabledReason).toBe("disabled");
    expect(items.find((t) => t.name === "fast")?.disabled).toBe(false);
  });

  it("returns nothing without a workspace", () => {
    vi.mocked(getCurrentWsId).mockReturnValueOnce(null);
    expect(buildTierPickItems(fakeQc(), "")).toEqual([]);
  });

  // M-660: a row names the member a run would use, not the tier's legacy
  // provider/model columns (those predate the member table and can be stale).
  it("names each tier by its active member's runtime and model", () => {
    const items = buildTierPickItems(
      fakeQc({
        tierMembers: {
          "tier-a": [
            member({ id: "m-disabled", position: -1, enabled: false, provider: "nope", model: "nope" }),
            member({ id: "m-b", position: 1, provider: "anthropic", model: "claude-sonnet" }),
            member({ id: "m-a", position: 0, provider: "google", model: "gemini-4-neon", runtime_id: "rt-2" }),
          ],
        },
      }),
      "",
    );
    expect(items.find((t) => t.name === "fast")).toMatchObject({
      provider: "google",
      model: "gemini-4-neon",
      runtimeId: "rt-2",
    });
  });

  it("falls back to the tier's legacy columns when it has no members", () => {
    const items = buildTierPickItems(fakeQc(), "");
    expect(items.find((t) => t.name === "fast")?.model).toBe("legacy-model-a");
  });

  // Manual-only tiers are refused at send for everyone but the owner
  // (roleExplicitTier), so the picker must not offer them as selectable.
  it("disables a manual-only tier for a non-owner", () => {
    auth.state = { user: { id: "user-member" } };
    const items = buildTierPickItems(
      fakeQc({
        members: [
          { user_id: "user-owner", name: "Owner", role: "owner" },
          { user_id: "user-member", name: "Member", role: "member" },
        ],
        tiers: [{ id: "tier-m", name: "manual", enabled: true, manual_only: true }],
      }),
      "",
    );
    expect(items.find((t) => t.name === "manual")).toMatchObject({
      disabled: true,
      disabledReason: "owner_only",
    });
  });

  it("offers a manual-only tier to the owner", () => {
    auth.state = { user: { id: "user-owner" } };
    const items = buildTierPickItems(
      fakeQc({
        tiers: [{ id: "tier-m", name: "manual", enabled: true, manual_only: true }],
      }),
      "",
    );
    expect(items.find((t) => t.name === "manual")).toMatchObject({ disabled: false });
    expect(items.find((t) => t.name === "manual")?.disabledReason).toBeUndefined();
  });

  it("reads the role's tier table", () => {
    const items = buildTierPickItems(
      fakeQc({ roleTiers: { engineer: [{ id: "tier-r", name: "role-fast", enabled: true }] } }),
      "",
      "engineer",
    );
    expect(items.filter((t) => !t.isAuto).map((t) => t.name)).toEqual(["role-fast"]);
  });

  // M-647: while the Role's tier query is pending, an unscoped tier must not
  // leak into the #tier picker — that is how a tier outside the Role gets
  // offered before its list arrives.
  it("offers nothing until the role's tier list has loaded", () => {
    expect(buildTierPickItems(fakeQcRoleNotLoaded(TIERS), "", "engineer")).toEqual([]);
  });
});

// M-660: picking a Role in the @ menu lands `@Role#` and arms the existing
// `#tier` suggestion; every other mention target keeps Tiptap's direct insert.
describe("@Role opens the tier picker", () => {
  const roleItem = { id: "role-1", label: "Reviewer", type: "agent", isRole: true } as never;

  it("inserts @Role# and arms the tier trigger just past the mention", () => {
    const { editor, insertContentAt, dispatch } = editorForFlow();
    createMentionSuggestion(fakeQc()).command?.({
      editor: editor as never,
      range: { from: 10, to: 12 },
      props: roleItem,
    } as never);
    expect(insertContentAt).toHaveBeenCalledWith(
      { from: 10, to: 12 },
      [
        { type: "mention", attrs: { id: "role-1", label: "Reviewer", type: "agent" } },
        { type: "text", text: "#" },
      ],
    );
    // A mention is a one-position atom: the `#` sits at from + 1.
    expect(arming.armSuggestionTrigger).toHaveBeenCalledWith(expect.anything(), 11);
    expect(dispatch).toHaveBeenCalledTimes(1);
  });

  it("keeps a plain Agent on the direct insert", () => {
    const { editor, insertContentAt } = editorForFlow();
    createMentionSuggestion(fakeQc()).command?.({
      editor: editor as never,
      range: { from: 10, to: 12 },
      props: { id: "agent-1", label: "Helper", type: "agent" } as never,
    } as never);
    expect(insertContentAt).toHaveBeenCalledWith(
      { from: 10, to: 12 },
      [
        { type: "mention", attrs: { id: "agent-1", label: "Helper", type: "agent" } },
        { type: "text", text: " " },
      ],
    );
    expect(arming.armSuggestionTrigger).not.toHaveBeenCalled();
  });

  it("inserts plainly for a Role with no tier table", () => {
    const { editor, insertContentAt } = editorForFlow();
    createMentionSuggestion(fakeQc()).command?.({
      editor: editor as never,
      range: { from: 10, to: 12 },
      props: { id: "role-no-tier", label: "Planner", type: "agent", isRole: true } as never,
    } as never);
    expect(insertContentAt).toHaveBeenCalledWith(
      { from: 10, to: 12 },
      [
        { type: "mention", attrs: { id: "role-no-tier", label: "Planner", type: "agent" } },
        { type: "text", text: " " },
      ],
    );
    expect(arming.armSuggestionTrigger).not.toHaveBeenCalled();
  });
});

describe("createTierPickSuggestion command", () => {
  it("stays hidden after a plain Agent mention", () => {
    const config = createTierPickSuggestion(fakeQc());
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Helper", id: "agent-1" },
    };
    const editor = {
      state: {
        doc: {
          content: { size: 40 },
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
    const config = createTierPickSuggestion(fakeQc());
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Reviewer", id: "role-1" },
    };
    const dispatched: unknown[] = [];
    const editor = {
      state: {
        doc: {
          content: { size: 40 },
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
    const config = createTierPickSuggestion(fakeQc());
    const mentionNode = {
      type: { name: "mention" },
      attrs: { type: "agent", label: "Reviewer#slow", id: "role-1" },
    };
    const editor = {
      state: {
        doc: {
          content: { size: 40 },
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

  // M-660 Auto: no explicit pick — the label stays bare and the `#` goes away.
  it("Auto drops the transient # and leaves the label untouched", () => {
    const config = createTierPickSuggestion(fakeQc());
    const { editor, tr, dispatch } = editorForFlow();
    config.command?.({
      editor: editor as never,
      range: { from: 11, to: 12 },
      props: { id: "auto", name: "", disabled: false, isAuto: true },
    } as never);
    expect(tr.setNodeMarkup).not.toHaveBeenCalled();
    expect(tr.delete).toHaveBeenCalledWith(11, 12);
    expect(dispatch).toHaveBeenCalled();
  });
});

// M-660: Esc, Space and outside clicks dismiss the picker; the `#` the Role
// pick inserted must not survive as literal text.
describe("tier picker dismissal", () => {
  const roleItem = { id: "role-1", label: "Reviewer", type: "agent", isRole: true } as never;

  function armedEditor() {
    const flow = editorForFlow();
    createMentionSuggestion(fakeQc()).command?.({
      editor: flow.editor as never,
      range: { from: 10, to: 12 },
      props: roleItem,
    } as never);
    return flow;
  }

  it("strips the # the Role pick inserted", () => {
    const { editor, tr, dispatch } = armedEditor();
    expect(dismissAutoTierTrigger(editor as never, { from: 11, to: 12 })).toBe(true);
    expect(tr.delete).toHaveBeenCalledWith(11, 12);
    expect(dispatch).toHaveBeenCalled();
  });

  it("leaves a plain @Role when a space already follows", () => {
    const flow = editorForFlow({ after: " " });
    createMentionSuggestion(fakeQc()).command?.({
      editor: flow.editor as never,
      range: { from: 10, to: 12 },
      props: roleItem,
    } as never);
    expect(dismissAutoTierTrigger(flow.editor as never, { from: 11, to: 12 })).toBe(true);
    expect(flow.tr.delete).toHaveBeenCalledWith(11, 12);
    expect(flow.tr.insertText).not.toHaveBeenCalled();
  });

  it("never strips a # the user typed", () => {
    const { editor, tr } = editorForFlow();
    expect(dismissAutoTierTrigger(editor as never, { from: 11, to: 12 })).toBe(false);
    expect(tr.delete).not.toHaveBeenCalled();
  });

  it("does nothing once a pick consumed the trigger", () => {
    // A successful pick already deleted the `#` and rewrote the label, so the
    // late onDismiss (outside click) must not delete prose.
    const flow = editorForFlow({ trigger: "" });
    createMentionSuggestion(fakeQc()).command?.({
      editor: flow.editor as never,
      range: { from: 10, to: 12 },
      props: roleItem,
    } as never);
    expect(dismissAutoTierTrigger(flow.editor as never, { from: 11, to: 12 })).toBe(true);
    expect(flow.tr.delete).not.toHaveBeenCalled();
    expect(flow.tr.insertText).not.toHaveBeenCalled();
  });
});

// M-647 review: the comment composer never mounts modelTiersOptions(role),
// so the suggestion itself must fetch it before offering anything.
describe("createTierPickSuggestion items", () => {
  it("fetches the Role's tier list in the composer before offering items", async () => {
    const ROLE_TIERS = [{ id: "tier-r", name: "role-fast", enabled: true }];
    const { qc, fetchQuery } = fakeQcFetchesRole(TIERS, ROLE_TIERS);
    const config = createTierPickSuggestion(qc);
    const editor = editorWithMention("role-1", "Reviewer");

    const items = await config.items?.({ query: "", editor: editor as never } as never);
    expect(fetchQuery).toHaveBeenCalled();
    expect((items ?? []).filter((tier) => !tier.isAuto).map((tier) => tier.name)).toEqual([
      "role-fast",
    ]);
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
