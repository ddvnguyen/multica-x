import { describe, expect, it } from "vitest";
import type { ModelTier, ModelTierMember } from "@multica/core/types";
import { activeTierPickMember, buildTierPickRows, buildTierPickTree, tierPickModelCount } from "./tier-pick-tree";

function tier(overrides: Partial<ModelTier> = {}): ModelTier {
  return {
    id: "tier-a",
    workspace_id: "ws",
    name: "fast",
    idx: 0,
    provider: "opencode-go",
    model: "deepseek-v4.1-flash",
    provider_slots: 1,
    enabled: true,
    roles: [],
    manual_only: false,
    auto_pick: true,
    quota_kind: "none",
    quota_kinds: [],
    is_free: true,
    ctx_max_tokens: 280000,
    compact_at_pct: 75,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

function member(overrides: Partial<ModelTierMember> = {}): ModelTierMember {
  return {
    id: "member-a",
    tier_id: "tier-a",
    position: 0,
    provider: "opencode-go",
    model: "deepseek-v4.1-flash",
    provider_slots: 1,
    resume_concurrency: 0,
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
    ...overrides,
  };
}

describe("buildTierPickTree", () => {
  it("groups one model under several harnesses and their runtimes", () => {
    const tree = buildTierPickTree(
      [tier()],
      new Map([
        [
          "tier-a",
          [
            member({
              id: "m1",
              position: 0,
              provider: "freebuff",
              runtime_id: "rt-freebuff",
            }),
            member({
              id: "m2",
              position: 1,
              provider: "opencode-go",
              runtime_id: "rt-go",
            }),
            member({
              id: "m3",
              position: 2,
              provider: "codebuddy",
            }),
          ],
        ],
      ]),
      { runtimeLabel: (id) => (id === "rt-freebuff" ? "Freebuff Desktop" : undefined) },
    );

    expect(tree).toHaveLength(1);
    const model = tree[0]!;
    expect(model.label).toBe("deepseek-v4.1-flash");
    expect(model.harnesses.map((harness) => harness.key)).toEqual([
      "freebuff",
      "opencode-go",
      "codebuddy",
    ]);
    expect(model.harnesses[0]!.entries[0]!.runtimeLabel).toBe("Freebuff Desktop");
    expect(model.harnesses[1]!.entries[0]!.runtimeLabel).toBe("rt-go");
    expect(model.harnesses[2]!.entries[0]!.runtimeLabel).toBe("Codebuddy");
    expect(model.harnesses[0]!.entries[0]!.tierLabel).toBe("#fast");
    expect(tierPickModelCount(model)).toBe(3);
  });

  it("falls back to the legacy tier columns when a tier has no members", () => {
    const [model] = buildTierPickTree([tier({ provider: "codebuddy", runtime_id: "rt-cb" })]);

    expect(model!.harnesses).toHaveLength(1);
    expect(model!.harnesses[0]!.key).toBe("codebuddy");
    const entry = model!.harnesses[0]!.entries[0]!;
    expect(entry.member).toBeUndefined();
    expect(entry.runtimeId).toBe("rt-cb");
    expect(entry.runtimeLabel).toBe("rt-cb");
  });

  it("hides disabled tiers and members unless asked to include them", () => {
    const tiers = [
      tier({ id: "on", name: "fast", idx: 0 }),
      tier({ id: "off", name: "slow", idx: 1, enabled: false }),
    ];
    const members = new Map<string, ModelTierMember[]>([
      [
        "on",
        [
          member({ id: "on-m", position: 0, enabled: true }),
          member({ id: "off-m", position: 1, enabled: false }),
        ],
      ],
    ]);

    const pickers = buildTierPickTree(tiers, members);
    expect(pickers).toHaveLength(1);
    expect(pickers[0]!.harnesses[0]!.entries.map((entry) => entry.key)).toEqual(["on:on-m"]);

    const admin = buildTierPickTree(tiers, members, { includeDisabled: true });
    expect(admin[0]!.harnesses[0]!.entries.map((entry) => entry.key)).toEqual([
      "on:on-m",
      "on:off-m",
      "off:legacy",
    ]);
  });

  it("orders models, harnesses and members by tier idx then member position", () => {
    const tree = buildTierPickTree(
      [tier({ id: "late", idx: 5, model: "sonnet-5-5" }), tier({ id: "early", idx: 0, model: "deepseek" })],
      new Map([
        ["late", [member({ id: "l1", tier_id: "late", model: "sonnet-5-5", position: 0 })]],
        [
          "early",
          [
            member({ id: "e2", tier_id: "early", model: "deepseek", position: 2, provider: "codebuddy" }),
            member({ id: "e1", tier_id: "early", model: "deepseek", position: 1, provider: "freebuff" }),
          ],
        ],
      ]),
    );

    expect(tree.map((model) => model.label)).toEqual(["deepseek", "sonnet-5-5"]);
    expect(tree[0]!.harnesses.map((harness) => harness.key)).toEqual(["freebuff", "codebuddy"]);
  });
});

// M-957: the flat Role tier list. One row per tier in idx order, carrying the
// member a run will actually use (first enabled, non-cooling in position
// order), falling back to the tier's legacy columns.
describe("buildTierPickRows (M-957)", () => {
  const NOW = new Date("2026-06-01T00:00:00Z").getTime();

  it("orders rows by the role tier idx", () => {
    const rows = buildTierPickRows(
      [tier({ id: "late", name: "late", idx: 5 }), tier({ id: "early", name: "early", idx: 0 })],
      new Map(),
      { now: NOW },
    );
    expect(rows.map((row) => row.tier.name)).toEqual(["early", "late"]);
  });

  it("picks the first enabled, non-cooling member in position order", () => {
    const rows = buildTierPickRows(
      [tier()],
      new Map([
        [
          "tier-a",
          [
            member({ id: "off", position: 0, enabled: false, model: "m-off" }),
            member({
              id: "cool",
              position: 1,
              enabled: true,
              model: "m-cool",
              cooldown_until: "2026-06-01T01:00:00Z",
            }),
            member({ id: "ready", position: 2, enabled: true, model: "m-ready", runtime_id: "rt-2" }),
            member({ id: "later", position: 3, enabled: true, model: "m-later" }),
          ],
        ],
      ]),
      { now: NOW },
    );
    expect(rows).toHaveLength(1);
    expect(rows[0]!.model).toBe("m-ready");
    expect(rows[0]!.runtimeId).toBe("rt-2");
    expect(rows[0]!.member?.id).toBe("ready");
    // ready + later can run; off is disabled and cool is cooling.
    expect(rows[0]!.activeMemberCount).toBe(2);
  });

  it("hides a tier whose members are all cooling, but admin mode still names the fallback", () => {
    const members = new Map([
      [
        "tier-a",
        [
          member({ id: "cool", position: 0, model: "m-cool", cooldown_until: "2026-06-01T01:00:00Z" }),
        ],
      ],
    ]);
    expect(buildTierPickRows([tier()], members, { now: NOW })).toHaveLength(0);

    const admin = buildTierPickRows([tier()], members, { includeDisabled: true, now: NOW });
    expect(admin[0]!.model).toBe("m-cool");
    expect(admin[0]!.activeMemberCount).toBe(0);
  });

  it("falls back to the legacy tier columns when a tier has no members", () => {
    const rows = buildTierPickRows(
      [tier({ provider: "freebuff", model: "m-legacy", runtime_id: "rt-cb" })],
      new Map(),
      { now: NOW },
    );
    expect(rows[0]!.model).toBe("m-legacy");
    expect(rows[0]!.provider).toBe("freebuff");
    expect(rows[0]!.runtimeId).toBe("rt-cb");
    expect(rows[0]!.member).toBeUndefined();
  });

  it("hides disabled, tier-cooling and fully-cooling tiers", () => {
    const rows = buildTierPickRows(
      [
        tier({ id: "on", name: "on", idx: 0 }),
        tier({ id: "disabled", name: "disabled", idx: 1, enabled: false }),
        tier({ id: "tier-cool", name: "tier-cool", idx: 2, cooldown_until: "2026-06-01T01:00:00Z" }),
        tier({ id: "members-cool", name: "members-cool", idx: 3 }),
      ],
      new Map([
        [
          "members-cool",
          [member({ id: "c", tier_id: "members-cool", cooldown_until: "2026-06-01T01:00:00Z" })],
        ],
      ]),
      { now: NOW },
    );
    expect(rows.map((row) => row.tier.name)).toEqual(["on"]);
  });

  it("activeTierPickMember skips cooling/disabled rows but still returns a fallback", () => {
    expect(
      activeTierPickMember(
        [
          member({ id: "off", position: 0, enabled: false }),
          member({ id: "cool", position: 1, cooldown_until: "2026-06-01T01:00:00Z" }),
        ],
        NOW,
      )?.id,
    ).toBe("cool");
    expect(activeTierPickMember([], NOW)).toBeUndefined();
  });
});
