import { describe, expect, it } from "vitest";
import { ModelTierSchema } from "./schemas";

// M-1330: roles default to Auto (0), older backends omit the field so it
// parses as 0, and the additive Auto suggestion fields parse alongside.
describe("ModelTierSchema min_difficulty (M-1330)", () => {
  it("defaults a missing min_difficulty to Auto (0)", () => {
    const tier = ModelTierSchema.parse({
      id: "tier-1",
      name: "fast",
      roles: ["engineer"],
      role_settings: [{ role: "engineer", auto_pick: true, idx: 0 }],
    });
    expect(tier.role_settings?.[0]?.min_difficulty).toBe(0);
  });

  it("accepts explicit 0..5 and rejects out-of-range values", () => {
    for (let level = 0; level <= 5; level += 1) {
      const tier = ModelTierSchema.parse({
        role_settings: [{ role: "engineer", min_difficulty: level }],
      });
      expect(tier.role_settings?.[0]?.min_difficulty).toBe(level);
    }
    expect(() =>
      ModelTierSchema.parse({ role_settings: [{ min_difficulty: 6 }] }),
    ).toThrow();
    expect(() =>
      ModelTierSchema.parse({ role_settings: [{ min_difficulty: -1 }] }),
    ).toThrow();
  });

  it("parses suggested_min_difficulty, empirical_quality and empirical_runs", () => {
    const tier = ModelTierSchema.parse({
      suggested_min_difficulty: 4,
      empirical_quality: 66,
      empirical_runs: 12,
    });
    expect(tier.suggested_min_difficulty).toBe(4);
    expect(tier.empirical_quality).toBe(66);
    expect(tier.empirical_runs).toBe(12);
  });
});
