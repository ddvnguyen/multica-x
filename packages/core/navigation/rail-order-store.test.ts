// @vitest-environment node
import { beforeEach, describe, expect, it } from "vitest";
import { RAIL_SPACES } from "../paths/spaces";
import { resolveRailOrder, useRailOrderStore } from "./rail-order-store";

describe("resolveRailOrder", () => {
  it("uses the default order until the user reorders", () => {
    expect(resolveRailOrder(null)).toEqual(RAIL_SPACES);
  });

  // NB: `decisions` is the fork's own rail space (M-253) and `docs` arrived
  // upstream; every saved order below carries both. Keep these lists in
  // step with RAIL_SPACES.
  it("inserts Docs and Decisions into a saved layout from before they existed", () => {
    expect(
      resolveRailOrder(["inbox", "work", "team", "autopilots"]),
    ).toEqual(["work", "docs", "team", "decisions", "autopilots"]);
  });

  it("keeps a saved order", () => {
    const saved = ["decisions", "work", "docs", "team", "autopilots"];
    expect(resolveRailOrder(saved)).toEqual(saved);
  });

  it("drops unknown and repeated ids", () => {
    expect(
      resolveRailOrder(["settings", 3, "work", "docs", "team", "work", "autopilots"]),
    ).toEqual(["work", "docs", "team", "decisions", "autopilots"]);
  });

  it("drops the retired Inbox space from an order saved before it moved into Work", () => {
    expect(
      resolveRailOrder(["inbox", "work", "docs", "team", "autopilots"]),
    ).toEqual(["work", "docs", "team", "decisions", "autopilots"]);
  });

  // M-711: Chat lost its rail tile, so an order saved while it had one must
  // not resurrect the space or leave a gap in the strip.
  it("drops the retired Chat space from a saved order", () => {
    expect(
      resolveRailOrder(["chat", "work", "docs", "team", "autopilots"]),
    ).toEqual(["work", "docs", "team", "decisions", "autopilots"]);
  });

  it("puts a space missing from the saved order after its default neighbour", () => {
    expect(resolveRailOrder(["team", "autopilots"])).toEqual([
      "work",
      "docs",
      "team",
      "decisions",
      "autopilots",
    ]);
  });
});

describe("useRailOrderStore", () => {
  beforeEach(() => {
    useRailOrderStore.setState({ order: null });
  });

  it("saves a custom order", () => {
    const order = ["decisions", "work", "docs", "team", "autopilots"] as const;
    useRailOrderStore.getState().setOrder(order);
    expect(useRailOrderStore.getState().order).toEqual(order);
  });

  it("forgets the order once it is back to the default", () => {
    useRailOrderStore
      .getState()
      .setOrder(["team", "work", "docs", "autopilots"]);
    useRailOrderStore.getState().setOrder(RAIL_SPACES);
    expect(useRailOrderStore.getState().order).toBeNull();
  });
});
