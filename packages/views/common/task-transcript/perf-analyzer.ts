// Ported from devmom/dsh-trajectory-debug (MIT).
//
// Pure-TS performance analyzer for the MMX AgentTranscriptDialog Trajectory
// tab. Derives wall/model/tool split, tool counts, error rates, slowest tools,
// cache hit ratio, and truncation counts from existing build-steps/build-lanes
// data plus task usage. No backend dependencies.

import type { TraceLanes, TraceStep, TraceCallStep } from "./build-steps";
import { isOutputTruncated } from "./build-timeline";

export type SlowTool = { tool: string; count: number; totalMs: number; maxMs: number };

export type PerfSummary = {
  wallMs: number;
  modelMs: number;
  toolMs: number;
  toolCount: number;
  errorCount: number;
  errorRate: number;
  slowestTools: SlowTool[];
  cacheHitRatio: number;
  truncatedCount: number;
  fidelityBadge: "Tier 1 (Estimated)" | "Tier 2 (Actual + Scaled)";
};

export type PerfInput = {
  lanes: TraceLanes | null;
  steps: TraceStep[];
  usage?: {
    input_tokens?: number;
    output_tokens?: number;
    cache_read_tokens?: number;
    cache_write_tokens?: number;
    cost_usd_ticks?: number;
  } | null;
};

export function analyzePerf(input: PerfInput, hasStepTelemetry = false): PerfSummary {
  const lanes = input.lanes;
  const steps = input.steps ?? [];
  const usage = input.usage ?? null;

  const wallMs = lanes?.totalMs ?? 0;
  const modelMs = lanes?.modelMs ?? 0;
  const toolMs = lanes?.toolMs ?? 0;

  const callSteps = steps.filter((s): s is TraceCallStep => s.kind === "call");
  const toolCount = callSteps.length;
  const errorCount = steps.filter((s) => s.kind === "error").length + callSteps.filter((s) => s.result && (s.result as { isError?: boolean }).isError === true).length;
  const errorRate = toolCount > 0 ? errorCount / toolCount : 0;

  const byTool = new Map<string, SlowTool>();
  for (const s of callSteps) {
    const tool = s.tool ?? "unknown";
    const dur = typeof s.durationMs === "number" ? s.durationMs : 0;
    const cur = byTool.get(tool) ?? { tool, count: 0, totalMs: 0, maxMs: 0 };
    cur.count += 1;
    cur.totalMs += dur;
    cur.maxMs = Math.max(cur.maxMs, dur);
    byTool.set(tool, cur);
  }
  const slowestTools = [...byTool.values()].sort((a, b) => b.totalMs - a.totalMs).slice(0, 5);

  const cacheRead = usage?.cache_read_tokens ?? 0;
  const cacheWrite = usage?.cache_write_tokens ?? 0;
  const inputTokens = usage?.input_tokens ?? 0;
  const denom = inputTokens + cacheRead + cacheWrite;
  const cacheHitRatio = denom > 0 ? cacheRead / denom : 0;

  const truncatedCount = callSteps.filter((s) => s.result !== undefined && isOutputTruncated(s.result)).length;

  const fidelityBadge: PerfSummary["fidelityBadge"] = hasStepTelemetry
    ? "Tier 2 (Actual + Scaled)"
    : "Tier 1 (Estimated)";

  return {
    wallMs,
    modelMs,
    toolMs,
    toolCount,
    errorCount,
    errorRate,
    slowestTools,
    cacheHitRatio,
    truncatedCount,
    fidelityBadge,
  };
}