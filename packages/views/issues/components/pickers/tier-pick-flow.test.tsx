// @vitest-environment jsdom

import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import type { ModelTier, ModelTierMember } from "@multica/core/types";
import enIssues from "../../../locales/en/issues.json";
import { TierPickFlow } from "./tier-pick-flow";

const TIER: ModelTier = {
  id: "tier-a",
  workspace_id: "ws",
  name: "deepseek-flash",
  idx: 0,
  provider: "freebuff",
  // Freebuff publishes opaque model ids (M-660): the picker must show the
  // catalog label, not this.
  model: "m-8db1ccbba6",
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
};

const MEMBERS: ModelTierMember[] = [
  {
    id: "m-freebuff",
    tier_id: "tier-a",
    position: 0,
    provider: "freebuff",
    model: "m-8db1ccbba6",
    runtime_id: "rt-freebuff",
    provider_slots: 1,
    resume_concurrency: 0,
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  },
  {
    id: "m-go",
    tier_id: "tier-a",
    position: 1,
    provider: "opencode-go",
    model: "m-8db1ccbba6",
    runtime_id: "rt-go",
    provider_slots: 1,
    resume_concurrency: 0,
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  },
];

// A model served by exactly one runtime: the runtime step would have a single
// row, so picking the model must pick the tier directly (M-683).
const SOLO_TIER: ModelTier = {
  ...TIER,
  id: "tier-solo",
  name: "solo-fast",
  model: "claude-sonnet-4",
};

const SOLO_MEMBERS: ModelTierMember[] = [
  {
    id: "m-solo",
    tier_id: "tier-solo",
    position: 0,
    provider: "freebuff",
    model: "claude-sonnet-4",
    runtime_id: "rt-freebuff",
    provider_slots: 1,
    resume_concurrency: 0,
    enabled: true,
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-01T00:00:00Z",
  },
];

// What each runtime's catalog says the opaque id means.
const CATALOG = vi.hoisted(() => ({
  "rt-freebuff": {
    models: [
      { id: "m-8db1ccbba6", label: "DeepSeek V4.1 Flash" },
      { id: "claude-sonnet-4", label: "Claude Sonnet 4" },
    ],
  },
  "rt-go": { models: [{ id: "m-8db1ccbba6", label: "DeepSeek V4.1 Flash (Go)" }] },
}));

vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "ws" }));
vi.mock("@tanstack/react-query", () => ({
  useQueries: ({ queries }: { queries: Array<{ queryKey: unknown[] }> }) =>
    queries.map((query) => ({
      data:
        query.queryKey[query.queryKey.length - 1] === "members"
          ? query.queryKey[3] === SOLO_TIER.id
            ? SOLO_MEMBERS
            : MEMBERS
          : CATALOG[String(query.queryKey[1]) as keyof typeof CATALOG],
    })),
  useQuery: () => ({
    data: [
      { id: "rt-freebuff", name: "Freebuff Desktop", provider: "freebuff" },
      { id: "rt-go", name: "OpenCode Go", provider: "opencode-go" },
    ],
  }),
}));
vi.mock("@multica/core/runtimes", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@multica/core/runtimes")>();
  return {
    ...actual,
    runtimeModelsOptions: (runtimeId: string) => ({
      queryKey: ["runtimes", runtimeId, "models"],
    }),
  };
});
vi.mock("@multica/core/workspace/queries", () => ({
  modelTierMembersOptions: (wsId: string, tierId: string) => ({
    queryKey: ["workspaces", wsId, "tiers", tierId, "members"],
  }),
}));
vi.mock("@multica/core/runtimes/queries", () => ({
  runtimeListOptions: (wsId: string) => ({ queryKey: ["runtimes", wsId] }),
}));

function renderFlow(onPick: (tierId: string) => void, onAuto?: () => void) {
  return render(
    <I18nProvider locale="en" resources={{ en: { issues: enIssues } }}>
      <TierPickFlow
        tiers={[TIER]}
        membersByTier={new Map([[TIER.id, MEMBERS]])}
        onPick={onPick}
        {...(onAuto ? { onAuto } : {})}
      />
    </I18nProvider>,
  );
}

function renderSoloFlow(onPick: (tierId: string) => void) {
  return render(
    <I18nProvider locale="en" resources={{ en: { issues: enIssues } }}>
      <TierPickFlow
        tiers={[SOLO_TIER]}
        membersByTier={new Map([[SOLO_TIER.id, SOLO_MEMBERS]])}
        onPick={onPick}
      />
    </I18nProvider>,
  );
}

describe("TierPickFlow", () => {
  // M-660: the harness step is gone (decision 01a20be2) — the model is the
  // only choice, and the runtimes that serve it are the leaf rows.
  it("walks model → runtime and picks the tier config", async () => {
    const user = userEvent.setup();
    const onPick = vi.fn();
    renderFlow(onPick);

    // The catalog label replaces the opaque id in the first step.
    await user.click(await screen.findByText("DeepSeek V4.1 Flash"));
    expect(screen.queryByText("Harness")).toBeNull();
    expect(await screen.findByText("Freebuff Desktop")).toBeTruthy();
    expect(await screen.findByText("OpenCode Go")).toBeTruthy();
    // The leaf shows the runtime name AND the tier config it belongs to.
    expect(await screen.findByText("#deepseek-flash · DeepSeek V4.1 Flash")).toBeTruthy();
    expect(screen.queryByText(/m-8db1ccbba6/)).toBeNull();
    await user.click(await screen.findByText("Freebuff Desktop"));

    expect(onPick).toHaveBeenCalledWith("tier-a");
  });

  it("offers the same model under a second runtime in the same step", async () => {
    const user = userEvent.setup();
    renderFlow(vi.fn());
    await user.click(await screen.findByText("DeepSeek V4.1 Flash"));

    expect(await screen.findByText("Freebuff Desktop")).toBeTruthy();
    expect(await screen.findByText("OpenCode Go")).toBeTruthy();
    // Each runtime keeps its own catalog label for the same model id.
    expect(await screen.findByText("#deepseek-flash · DeepSeek V4.1 Flash (Go)")).toBeTruthy();
  });

  it("picks a single-runtime model directly and never opens the runtime step", async () => {
    const user = userEvent.setup();
    const onPick = vi.fn();
    renderSoloFlow(onPick);

    // The row still names the runtime and tier config inline, because the
    // second step — where that context used to live — is gone.
    expect(await screen.findByText("Freebuff Desktop · #solo-fast")).toBeTruthy();
    await user.click(await screen.findByText("Claude Sonnet 4"));

    expect(onPick).toHaveBeenCalledWith("tier-solo");
    // Still on the model list: no runtime section was rendered.
    expect(screen.queryByText("Runtime")).toBeNull();
    expect(screen.queryByText("← Models")).toBeNull();
  });

  it("renders the Auto row when the caller allows it", async () => {
    const user = userEvent.setup();
    const onAuto = vi.fn();
    renderFlow(vi.fn(), onAuto);

    await user.click(await screen.findByText("Auto (resolver picks)"));
    expect(onAuto).toHaveBeenCalled();
  });
});
