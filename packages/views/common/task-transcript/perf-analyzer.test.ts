import { describe, expect, it } from "vitest";
import { analyzePerf } from "./perf-analyzer";

describe("perf-analyzer", () => {
  it("computes basic perf", () => {
    const res = analyzePerf({
      lanes: { wall: [{ startMs: 0, endMs: 100 }], model: [{ startMs: 0, endMs: 40 }], tools: [{ startMs: 40, endMs: 100, tool: "bash" }] },
      steps: [{ kind: "call", tool: "bash", durationMs: 60, truncated: true }],
      usage: { input_tokens: 10, cache_read_tokens: 5 },
    });
    expect(res.wallMs).toBe(100);
    expect(res.modelMs).toBe(40);
    expect(res.toolMs).toBe(60);
    expect(res.toolCount).toBe(1);
    expect(res.truncatedCount).toBe(1);
    expect(res.cacheHitRatio).toBeCloseTo(5 / 15);
  });

  it("marks tier2 when telemetry", () => {
    const res = analyzePerf({ steps: [] }, true);
    expect(res.fidelityBadge).toBe("Tier 2 (Actual + Scaled)");
  });
});