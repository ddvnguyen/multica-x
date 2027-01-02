// @vitest-environment jsdom

import { cleanup, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import enMoct from "../../../locales/en/moct.json";
import { renderWithI18n } from "../../../test/i18n";
import { InboxRowTier } from "./inbox-row-tier";

vi.mock("../../../issues/components/latest-run-tier-badge", () => ({
  LatestRunTierBadge: ({ stamp }: { stamp: { tier_name?: string } }) => <span data-testid="badge">{stamp.tier_name}</span>,
}));

const stamp = { tier_id: "tier-fast", tier_name: "fast" };

describe("InboxRowTier (M-1284)", () => {
  afterEach(cleanup);

  it("collapses to an icon naming the tier on a compact row", () => {
    renderWithI18n(<InboxRowTier stamp={stamp} compact />);
    expect(screen.getByTitle(`${enMoct.agents.profile_card.tier_label}: fast`)).toBeInTheDocument();
    expect(screen.queryByTestId("badge")).not.toBeInTheDocument();
  });

  it("shows the badge on a two-line row", () => {
    renderWithI18n(<InboxRowTier stamp={stamp} compact={false} />);
    expect(screen.getByTestId("badge")).toHaveTextContent("fast");
  });

  it("renders nothing for a run without a tier", () => {
    const { container } = renderWithI18n(<InboxRowTier stamp={{ model_override: "m" }} compact />);
    expect(container).toBeEmptyDOMElement();
  });
});
