// Ported from devmom/dsh-trajectory-debug (MIT).
//
// Pure-TS performance analyzer for the MMX AgentTranscriptDialog Trajectory
// tab. Derives wall/model/tool split, tool counts, error rates, slowest tools,
// cache hit ratio, and truncation counts from existing build-steps/build-lanes
// data plus task usage. No backend dependencies.

export type PerfInput = {
  lanes?: {
    wall?: Array<{ startMs?: number; endMs?: number }>;
    model?: Array<{ startMs?: number; endMs?: number }>;
    tools?: Array<{ startMs?: number; endMs?: number; tool?: string; error?: boolean }>;
  } | null;
  steps?: Array<{
    kind?: string;
    tool?: string;
    durationMs?: number;
    error?: boolean;
    truncated?: boolean;
  }>;
  usage?: {
    input_tokens?: number;
    output_tokens?: number;
    cache_read_tokens?: number;
    cache_write_tokens?: number;
    cost_usd_ticks?: number;
  } | null;
};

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

function sumRange(items?: Array<{ startMs?: number; endMs?: number }>): number {
  if (!items) return 0;
  return items.reduce((s, r) => {
    const a = typeof r.startMs === "number" ? r.startMs : 0;
    const b = typeof r.endMs === "number" ? r.endMs : a;
    return s + Math.max(0, b - a);
  }, 0);
}

export function analyzePerf(input: PerfInput, hasStepTelemetry = false): PerfSummary {
  const lanes = input.lanes ?? {};
  const steps = input.steps ?? [];
  const usage = input.usage ?? null;

  const wallMs = sumRange(lanes.wall);
  const modelMs = sumRange(lanes.model);
  const toolMs = sumRange(lanes.tools);

  const toolSteps = steps.filter((s) => s.kind === "call" || !!s.tool);
  const toolCount = toolSteps.length;
  const errorCount = steps.filter((s) => s.error === true).length;
  const errorRate = toolCount > 0 ? errorCount / toolCount : 0;

  const byTool = new Map<string, SlowTool>();
  for (const s of toolSteps) {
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

  const truncatedCount = steps.filter((s) => s.truncated === true).length;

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
