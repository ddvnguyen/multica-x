// @vitest-environment jsdom

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import type { ModelTier } from "@multica/core/types";
import { afterEach, describe, expect, it, vi } from "vitest";
import enIssues from "../../locales/en/issues.json";
import enCommon from "../../locales/en/common.json";
import enMoct from "../../locales/en/moct.json";
import { TierBadge } from "./tier-badge";

const TEST_RESOURCES = {
  en: { common: enCommon, issues: enIssues, moct: enMoct },
};

const TIERS: ModelTier[] = [
  {
    id: "tier-a", workspace_id: "ws", name: "fast", idx: 0,
    runtime_id: "rt-a", provider: "codebuddy", model: "model-a",
    provider_slots: 1, enabled: true, roles: [], manual_only: false, auto_pick: true, quota_kind: "none", quota_kinds: [], is_free: true, ctx_max_tokens: 280000, compact_at_pct: 75, created_at: "", updated_at: "",
  },
];

vi.mock("@multica/core/workspace/queries", () => ({
  modelTiersOptions: (wsId: string) => ({
    enabled: wsId !== "",
    queryKey: ["model-tiers", wsId],
    queryFn: async () => TIERS,
  }),
}));

const CATALOG = vi.hoisted(() => ({
  "rt-a": {
    models: [
      { id: "model-a", label: "Model A Display" },
      { id: "m-8db1ccbba6", label: "DeepSeek V4.1 Flash" },
    ],
  },
}));

vi.mock("@multica/core/runtimes", () => ({
  runtimeModelsOptions: (runtimeId: string | null | undefined) => ({
    enabled: Boolean(runtimeId),
    queryKey: ["runtime-models", runtimeId],
    queryFn: async () => CATALOG[runtimeId as keyof typeof CATALOG] ?? { models: [] },
  }),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws" }),
}));

function renderBadge(props: {
  tierId?: string;
  tierName?: string;
  modelOverride?: string;
  runtimeId?: string;
  explicit?: boolean;
  parked?: boolean;
  failoverFrom?: {
    tierId?: string | null;
    tierName?: string | null;
    reason?: string | null;
  } | null;
}) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={queryClient}>
        <TierBadge {...props} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

// M-359: the run record shows which tier stamped a task and whether the
// sender pinned it (explicit) or the resolver picked it (auto), plus the
// parked state for a queued-behind-capacity row.
describe("TierBadge", () => {
  it("renders nothing without a tier id", () => {
    const { container } = renderBadge({});
    expect(container.textContent).toBe("");
  });

  it("shows the tier name for an auto pick", async () => {
    renderBadge({ tierId: "tier-a" });
    expect(await screen.findByText("fast", {}, { timeout: 2000 })).toBeTruthy();
  });

  // M-999: the chip is the minimal tier label only; explicit/auto, parked and
  // model detail live in the tooltip.
  it("keeps the chip minimal for an explicit pick, with the pin note in the tooltip", async () => {
    renderBadge({ tierId: "tier-a", explicit: true });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    expect(screen.queryByText(/explicit/)).toBeNull();
    await userEvent.hover(badge);
    expect(
      await screen.findByText("Pinned to tier fast by the sender.", {}, { timeout: 2000 }),
    ).toBeTruthy();
  });

  it("keeps the chip minimal for a parked row, with the waiting note in the tooltip", async () => {
    renderBadge({ tierId: "tier-a", parked: true });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    expect(screen.queryByText(/waiting/)).toBeNull();
    await userEvent.hover(badge);
    expect(
      await screen.findByText(/Pinned to tier fast — waiting for a free slot\./, {}, { timeout: 2000 }),
    ).toBeTruthy();
  });

  // M-683: the read-time stamp names the run even when the tier catalog has
  // not loaded or the tier was deleted after the run was stamped.
  it("renders from the read-time stamp without the catalog", async () => {
    renderBadge({ tierId: "tier-deleted", tierName: "fast-live", modelOverride: "model-a" });
    expect(await screen.findByText("fast-live", {}, { timeout: 2000 })).toBeTruthy();
  });

  it("keeps the model off the chip and names its runtime catalog label in the tooltip", async () => {
    renderBadge({
      tierId: "tier-a",
      tierName: "fast",
      modelOverride: "m-8db1ccbba6",
      runtimeId: "rt-a",
    });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    expect(screen.queryByText(/DeepSeek V4\.1 Flash/)).toBeNull();
    expect(screen.queryByText(/m-8db1ccbba6/)).toBeNull();
    await userEvent.hover(badge);
    expect(
      await screen.findByText(/DeepSeek V4\.1 Flash/, {}, { timeout: 2000 }),
    ).toBeTruthy();
  });

  it("renders the model alone when the run carries no tier", async () => {
    renderBadge({ modelOverride: "model-a", runtimeId: "rt-a" });
    expect(await screen.findByText("Model A Display", {}, { timeout: 2000 })).toBeTruthy();
  });

  // M-907: the S3 lineage adds a "switched from" line to the tooltip when
  // the stamped run is a failover replacement.
  it("adds the switched-from line when the run failed over", async () => {
    renderBadge({
      tierId: "tier-a",
      failoverFrom: { tierId: "tier-old", tierName: "old", reason: "provider_quota_limit" },
    });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    await userEvent.hover(badge);
    expect(
      await screen.findByText(/Switched from old: provider_quota_limit\./, {}, { timeout: 2000 }),
    ).toBeTruthy();
  });

  it("omits the switched-from line without failover lineage", async () => {
    renderBadge({ tierId: "tier-a" });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    await userEvent.hover(badge);
    await screen.findByText(/picked by the resolver/, {}, { timeout: 2000 });
    expect(screen.queryByText(/Switched from/)).toBeNull();
  });
});
