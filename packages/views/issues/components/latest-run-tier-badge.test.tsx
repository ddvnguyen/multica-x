// @vitest-environment jsdom

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { I18nProvider } from "@multica/core/i18n/react";
import type { IssueLatestRunStamp, ModelTier } from "@multica/core/types";
import { afterEach, describe, expect, it, vi } from "vitest";
import enIssues from "../../locales/en/issues.json";
import enCommon from "../../locales/en/common.json";
import enMoct from "../../locales/en/moct.json";
import { LatestRunTierBadge } from "./latest-run-tier-badge";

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

vi.mock("@multica/core/runtimes", () => ({
  runtimeModelsOptions: (runtimeId: string | null | undefined) => ({
    enabled: Boolean(runtimeId),
    queryKey: ["runtime-models", runtimeId],
    queryFn: async () => ({ models: [] }),
  }),
}));

vi.mock("@multica/core/paths", () => ({
  useCurrentWorkspace: () => ({ id: "ws" }),
}));

function renderStamp(stamp?: IssueLatestRunStamp | null) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <I18nProvider locale="en" resources={TEST_RESOURCES}>
      <QueryClientProvider client={queryClient}>
        <LatestRunTierBadge stamp={stamp} />
      </QueryClientProvider>
    </I18nProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

// M-907: the row badge reads the latest_run stamp. It renders the tier for
// Role-triggered runs and nothing extra for plain-Agent runs — tightened past
// TierBadge's own rule (which would name a stamped model alone) so a legacy
// fallback overwrite never adds a chip to a row the resolver never tiered.
describe("LatestRunTierBadge", () => {
  it("renders nothing without a stamp", () => {
    const { container } = renderStamp(undefined);
    expect(container.textContent).toBe("");
  });

  it("renders nothing for a plain-Agent run", () => {
    const { container } = renderStamp({});
    expect(container.textContent).toBe("");
  });

  it("renders nothing for a model-only stamp", () => {
    const { container } = renderStamp({ model_override: "model-a", runtime_id: "rt-a" });
    expect(container.textContent).toBe("");
  });

  it("renders the tier without the model on the badge", async () => {
    renderStamp({ tier_id: "tier-a", model_override: "model-a" });
    expect(await screen.findByText("fast", {}, { timeout: 2000 })).toBeTruthy();
    expect(screen.queryByText(/model-a/)).toBeNull();
  });

  it("renders the read-time name when the tier was deleted", async () => {
    renderStamp({ tier_id: "tier-gone", tier_name: "fast-live" });
    expect(await screen.findByText("fast-live", {}, { timeout: 2000 })).toBeTruthy();
  });

  it("carries the failover lineage into the tooltip", async () => {
    renderStamp({
      tier_id: "tier-a",
      failover_from: { tier_id: "tier-old", tier_name: "old", reason: "provider_quota_limit" },
    });
    const badge = await screen.findByText("fast", {}, { timeout: 2000 });
    await userEvent.hover(badge);
    expect(
      await screen.findByText(/Switched from old: provider_quota_limit\./, {}, { timeout: 2000 }),
    ).toBeTruthy();
  });
});
