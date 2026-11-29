// @vitest-environment node
import { describe, it, expect } from "vitest";
import { formatAgentRunName } from "./agent-run-name";

const TIER_ID = "11111111-2222-3333-4444-555555555555";

describe("formatAgentRunName", () => {
  it("uses the server-hydrated tier name", () => {
    expect(
      formatAgentRunName("Architect Role", { tier_id: TIER_ID, tier_name: "gemini-4-neon" }),
    ).toBe("Architect Role[gemini-4-neon]");
  });

  it("reflects a tier rename (the name is read-time, not stored on the run)", () => {
    expect(
      formatAgentRunName(
        "Architect Role",
        { tier_id: TIER_ID, tier_name: "gemini-4-neon-renamed" },
        "gemini-4-neon",
      ),
    ).toBe("Architect Role[gemini-4-neon-renamed]");
  });

  it("falls back to the cached tier name when the server omitted tier_name", () => {
    expect(formatAgentRunName("Architect Role", { tier_id: TIER_ID }, "gemini-4-neon")).toBe(
      "Architect Role[gemini-4-neon]",
    );
  });

  it("falls back to the stamped model when the tier was deleted", () => {
    expect(
      formatAgentRunName(
        "Architect Role",
        { tier_id: TIER_ID, tier_name: "", model_override: "gemini-4-neon" },
        null,
      ),
    ).toBe("Architect Role[gemini-4-neon]");
  });

  it("names an untiered run by its model override", () => {
    expect(formatAgentRunName("Claude Architect", { model_override: "claude-opus-5" })).toBe(
      "Claude Architect[claude-opus-5]",
    );
  });

  it("falls back to the first 8 characters of the tier id", () => {
    expect(formatAgentRunName("Architect Role", { tier_id: TIER_ID })).toBe(
      "Architect Role[11111111]",
    );
  });

  it("leaves a plain Agent run bare", () => {
    expect(formatAgentRunName("Claude Architect", {})).toBe("Claude Architect");
    expect(
      formatAgentRunName("Claude Architect", { tier_id: null, model_override: null }, null),
    ).toBe("Claude Architect");
  });

  it("never renders an empty suffix for a partially known tier", () => {
    expect(formatAgentRunName("Architect Role", { tier_id: "" }, "")).toBe("Architect Role");
  });
});
