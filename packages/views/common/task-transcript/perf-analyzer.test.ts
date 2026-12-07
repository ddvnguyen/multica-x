import { describe, expect, it } from "vitest";
import { analyzePerf } from "./perf-analyzer";

describe("perf-analyzer", () => {
  it("computes basic perf", () => {
    const res = analyzePerf({
      lanes: { totalMs: 100, modelMs: 40, toolMs: 60, model: [], tool: [] },
      steps: [{ kind: "call", seq: 1, tool: "bash", durationMs: 60, call: undefined as any, result: { type: "tool_result", seq: 2, output: "x".repeat(40000), output_truncated: true } as any }],
      usage: { input_tokens: 10, cache_read_tokens: 5 },
    } as any);
    expect(res.wallMs).toBe(100);
    expect(res.modelMs).toBe(40);
    expect(res.toolMs).toBe(60);
    expect(res.toolCount).toBe(1);
    expect(res.truncatedCount).toBe(1);
    expect(res.cacheHitRatio).toBeCloseTo(5 / 15);
  });

  it("marks tier2 when telemetry", () => {
    const res = analyzePerf({ lanes: null, steps: [] }, true);
    expect(res.fidelityBadge).toBe("Tier 2 (Actual + Scaled)");
  });
});