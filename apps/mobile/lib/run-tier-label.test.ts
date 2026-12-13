import { describe, expect, it } from "vitest";
import { runTierLabel } from "./run-tier-label";

describe("runTierLabel", () => {
  it("renders tier name and model together", () => {
    expect(
      runTierLabel({ tier_id: "tier-1", tier_name: "opus-fast", model_override: "claude-opus-5-5" }),
    ).toEqual({
      name: "opus-fast",
      model: "claude-opus-5-5",
      text: "opus-fast · claude-opus-5-5",
      parked: false,
    });
  });

  it("falls back to the tier id prefix when the read-time name is missing", () => {
    expect(runTierLabel({ tier_id: "0123456789abcdef" }).text).toBe("01234567");
  });

  it("renders a model-only run (agent override, no tier)", () => {
    expect(runTierLabel({ model_override: "opencode/muse-ember-1.1-free" }).text).toBe(
      "opencode/muse-ember-1.1-free",
    );
  });

  it("renders nothing for a plain-agent run", () => {
    const label = runTierLabel({});
    expect(label.text).toBeNull();
    expect(label).toMatchObject({ name: "", model: "", parked: false });
  });

  it("ignores blank stamps", () => {
    expect(runTierLabel({ tier_name: "   ", model_override: "" }).text).toBeNull();
  });

  it("flags a parked row", () => {
    expect(runTierLabel({ tier_name: "go-beam", tier_parked: true }).parked).toBe(true);
  });
});
