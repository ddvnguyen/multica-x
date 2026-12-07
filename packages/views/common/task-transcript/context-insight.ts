// Ported from bowenliang123/dsh-context (Apache-2.0).
//
// Pure-TS context-insight helpers for the MMX AgentTranscriptDialog. These
// functions never throw on absent/partial fields: callers (and tests) rely on
// graceful degradation to stream-only estimation. No DSH/Cordis dependencies.

export type InitContextPart = {
  part?: string;
  kind?: string;
  name?: string;
  tokens?: number;
  budget?: number;
  over?: boolean;
  measured?: boolean;
  trimmed?: boolean;
  note?: string;
  backend?: string;
  bytes?: number;
  latency_ms?: number;
  entries?: Array<{ id?: string; type?: string; title?: string; body?: string; bytes?: number; tokens?: number }>;
};

export type InitContext = {
  schema?: string;
  parts?: InitContextPart[];
  total_tokens?: number;
  measured_tokens?: number;
  band?: { min?: number; max?: number } | [number, number] | number[];
  in_band?: boolean;
  prefix_sha256?: string;
  envelope?: unknown;
};

export type ContextCategoryKey =
  | "system"
  | "rules"
  | "skills"
  | "memory"
  | "task"
  | "assistant"
  | "tools";

export type ContextCategory = {
  key: ContextCategoryKey;
  label: string;
  tokens: number;
};

export type ContextFidelity =
  | "Anchored (init_context + stream)"
  | "Anchored (measured step telemetry)"
  | "Estimated (receipt + stream)"
  | "Estimated (stream only)";

export type ContextBrowserItem = {
  id: string;
  category: ContextCategoryKey;
  label: string;
  tokens: number;
  detail?: string;
};

export type DnaItem = {
  index: number;
  label: string;
  category: ContextCategoryKey;
  tokens: number;
};

export type ContextEvolutionPoint = {
  seq: number;
  total: number;
  delta: number;
};

const CATEGORY_LABELS: Record<ContextCategoryKey, string> = {
  system: "System / Brief",
  rules: "Rules / Project",
  skills: "Skills",
  memory: "Memory (MOCT)",
  task: "Task Prompt",
  assistant: "Assistant / Thinking",
  tools: "Tool Calls & Results",
};

function safeNumber(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

export function estimateTokens(text: string): number {
  if (!text) return 0;
  return Math.ceil(text.length / 4);
}

export function parseInitContext(value: unknown): InitContext | null {
  if (!value || typeof value !== "object") return null;
  const obj = value as Record<string, unknown>;
  const parts = Array.isArray(obj.parts) ? (obj.parts as InitContextPart[]) : undefined;
  let band: InitContext["band"];
  if (obj.band && typeof obj.band === "object") {
    band = obj.band as InitContext["band"];
  } else if (Array.isArray(obj.band)) {
    band = obj.band as number[];
  }
  return {
    schema: typeof obj.schema === "string" ? obj.schema : (typeof obj.version === "string" ? obj.version : undefined),
    parts,
    total_tokens: safeNumber(obj.total_tokens),
    measured_tokens: safeNumber(obj.measured_tokens),
    band,
    in_band: typeof obj.in_band === "boolean" ? obj.in_band : undefined,
    prefix_sha256: typeof obj.prefix_sha256 === "string" ? obj.prefix_sha256 : undefined,
    envelope: obj.envelope,
  };
}

function partTokens(part: InitContextPart): number {
  if (typeof part.tokens === "number") return safeNumber(part.tokens);
  if (typeof part.bytes === "number") return Math.ceil(part.bytes / 4);
  if (Array.isArray(part.entries)) {
    return part.entries.reduce((sum, e) => {
      if (typeof e.tokens === "number") return sum + safeNumber(e.tokens);
      if (typeof e.bytes === "number") return sum + Math.ceil(e.bytes / 4);
      if (typeof e.body === "string") return sum + Math.ceil(e.body.length / 4);
      return sum;
    }, 0);
  }
  return 0;
}

function classifyPart(part: InitContextPart): ContextCategoryKey {
  const key = (part.part ?? part.kind ?? part.name ?? "").toLowerCase();
  if (key === "skills" || key.includes("skill")) return "skills";
  if (key === "memory") return "memory";
  if (key === "tools" || key.includes("tool")) return "tools";
  if (key === "project" || key.includes("rule")) return "rules";
  if (key === "task" || key.includes("prompt") || key.includes("user")) return "task";
  if (key === "assistant" || key.includes("thinking")) return "assistant";
  if (key === "instructions" || key === "seed" || key === "system" || key.includes("brief")) return "system";
  return "system";
}

export function buildContextComposition(input: {
  initContext: InitContext | null;
  receiptTokens?: Record<string, number>;
  steps?: Array<{ kind?: string; text?: string; tool?: string; call?: { input?: unknown }; result?: { output?: string; output_truncated?: boolean } }>;
  lastContextTokens?: number;
}): ContextCategory[] {
  const totals: Record<ContextCategoryKey, number> = {
    system: 0,
    rules: 0,
    skills: 0,
    memory: 0,
    task: 0,
    assistant: 0,
    tools: 0,
  };

  const ic = input.initContext;
  if (ic && Array.isArray(ic.parts) && ic.parts.length > 0) {
    for (const part of ic.parts) {
      totals[classifyPart(part)] += partTokens(part);
    }
  } else if (input.receiptTokens) {
    for (const [k, v] of Object.entries(input.receiptTokens)) {
      const key = k.toLowerCase();
      if (key.includes("skill")) totals.skills += v;
      else if (key.includes("memory")) totals.memory += v;
      else if (key.includes("tool")) totals.tools += v;
      else if (key.includes("rule") || key.includes("project")) totals.rules += v;
      else if (key.includes("task") || key.includes("prompt") || key.includes("user")) totals.task += v;
      else if (key.includes("assistant")) totals.assistant += v;
      else totals.system += v;
    }
  }

  let assistantStepTokens = 0;
  let toolStepTokens = 0;
  if (input.steps) {
    for (const s of input.steps) {
      if (s.kind === "call") {
        const inputText = s.call?.input ? JSON.stringify(s.call.input) : "";
        const outputText = s.result?.output ?? "";
        const base = Math.ceil((inputText.length + outputText.length) / 4);
        toolStepTokens += s.result?.output_truncated ? Math.max(base, 8192 / 4) : base;
      } else {
        assistantStepTokens += Math.ceil((s.text ?? "").length / 4);
      }
    }
  }
  if (assistantStepTokens > 0) totals.assistant += assistantStepTokens;
  if (toolStepTokens > 0) totals.tools += toolStepTokens;

  // Anchor totals to provider-reported final context size when available.
  if (input.lastContextTokens && input.lastContextTokens > 0) {
    const currentTotal = Object.values(totals).reduce((a, b) => a + b, 0);
    if (currentTotal > 0) {
      const scale = input.lastContextTokens / currentTotal;
      for (const k of Object.keys(totals) as ContextCategoryKey[]) {
        totals[k] = Math.round(totals[k] * scale);
      }
    }
  }

  return (Object.keys(totals) as ContextCategoryKey[]).map((key) => ({
    key,
    label: CATEGORY_LABELS[key],
    tokens: Math.max(0, Math.round(totals[key])),
  }));
}

export function anchoredParts(parts: InitContextPart[], anchorTotal: number): InitContextPart[] {
  const baseTotal = parts.reduce((s, p) => s + partTokens(p), 0);
  if (baseTotal <= 0 || anchorTotal <= 0) return parts;
  const scale = anchorTotal / baseTotal;
  return parts.map((p) => ({ ...p, tokens: Math.round(partTokens(p) * scale) }));
}

export type TelemetryPoint = {
  seq: number;
  event_kind?: string;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  context_tokens?: number;
  duration_ms?: number;
};

/**
 * Context evolution anchored to measured per-step telemetry (Tier-2a).
 * Each point plots the provider-reported cumulative context size; the delta
 * is the step's own token cost. Falls back to the estimator when the list
 * is empty — callers check fidelity first.
 */
export function buildTelemetryEvolution(telemetry: TelemetryPoint[]): ContextEvolutionPoint[] {
  return telemetry.map((e) => ({
    seq: e.seq,
    total: safeNumber(e.context_tokens),
    delta:
      safeNumber(e.input_tokens) +
      safeNumber(e.output_tokens) +
      safeNumber(e.cache_read_tokens) +
      safeNumber(e.cache_write_tokens),
  }));
}

export function buildContextEvolution(input: {
  steps: Array<{ seq: number; text?: string; kind?: string }>;
  initContext: InitContext | null;
  lastContextTokens?: number;
}): ContextEvolutionPoint[] {
  const base = input.initContext && Array.isArray(input.initContext.parts)
    ? input.initContext.parts.reduce((s, p) => s + partTokens(p), 0)
    : 0;
  const anchor = input.lastContextTokens && input.lastContextTokens > 0 ? input.lastContextTokens : null;
  const points: ContextEvolutionPoint[] = [];
  let running = base > 0 ? base : 0;
  // If no base, start from a small floor so deltas are visible.
  if (running === 0) running = 0;

  // We emit one point per step; total grows by estimated delta.
  let prev = running;
  for (const step of input.steps) {
    const delta = estimateTokens(step.text ?? "");
    running += step.kind === "tool_result" || step.kind === "call" ? delta : Math.round(delta * 0.5);
    points.push({ seq: step.seq, total: running, delta: running - prev });
    prev = running;
  }

  if (anchor && points.length > 0) {
    // Proportionally scale totals so the last point anchors to provider total.
    const lastPoint = points[points.length - 1];
    if (!lastPoint) return points;
    const last = lastPoint.total;
    if (last > 0) {
      const scale = anchor / last;
      let prevScaled = Math.round((base > 0 ? base : 0) * scale);
      for (const p of points) {
        const scaled = Math.round(p.total * scale);
        p.delta = scaled - prevScaled;
        p.total = scaled;
        prevScaled = scaled;
      }
    }
  }
  // If no steps but anchor present, emit a single baseline point.
  if (points.length === 0 && (base > 0 || anchor)) {
    points.push({ seq: 0, total: anchor ?? base, delta: 0 });
  }
  return points;
}

export function buildContextBrowser(input: {
  initContext: InitContext | null;
  receiptWarnings?: string[];
  memoryEntries?: Array<{ id?: string; title?: string; body?: string; tokens?: number }>;
  steps: Array<{ seq: number; tool?: string; text?: string; truncated?: boolean }>;
  toolDetailsHidden?: boolean;
}): ContextBrowserItem[] {
  const items: ContextBrowserItem[] = [];
  const ic = input.initContext;
  if (ic && Array.isArray(ic.parts)) {
    ic.parts.forEach((part, idx) => {
      const key = classifyPart(part);
      const tokens = partTokens(part);
      const label = part.part ?? part.name ?? part.kind ?? `part-${idx + 1}`;
      items.push({ id: `ic-${idx}`, category: key, label, tokens, detail: part.backend });
      if (Array.isArray(part.entries)) {
        part.entries.forEach((e, i) => {
          items.push({
            id: `ic-${idx}-e-${i}`,
            category: "memory",
            label: e.title ?? e.id ?? `entry-${i + 1}`,
            tokens: safeNumber(e.tokens ?? (e.bytes ? Math.ceil(e.bytes / 4) : estimateTokens(e.body ?? ""))),
          });
        });
      }
    });
  }
  if (!ic && input.memoryEntries) {
    input.memoryEntries.forEach((e, i) => {
      items.push({
        id: `mem-${i}`,
        category: "memory",
        label: e.title ?? e.id ?? `entry-${i + 1}`,
        tokens: safeNumber(e.tokens ?? estimateTokens(e.body ?? "")),
      });
    });
  }
  if (input.receiptWarnings) {
    input.receiptWarnings.forEach((w, i) => {
      items.push({ id: `warn-${i}`, category: "system", label: w, tokens: 0, detail: "warning" });
    });
  }
  if (!input.toolDetailsHidden) {
    input.steps.forEach((s) => {
      if (s.truncated) {
        items.push({
          id: `trunc-${s.seq}`,
          category: "tools",
          label: s.tool ? `${s.tool} (truncated)` : `step ${s.seq} (truncated)`,
          tokens: 8192 / 4,
          detail: "≥8 KiB lower bound",
        });
      }
    });
  }
  items.sort((a, b) => b.tokens - a.tokens);
  return items;
}

export function buildDnaList(steps: Array<{ seq: number; label: string; category: ContextCategoryKey; tokens: number }>): DnaItem[] {
  return steps.map((s, i) => ({ index: i + 1, label: s.label, category: s.category, tokens: s.tokens }));
}

export function fidelityBadge(input: {
  initContext: InitContext | null;
  lastContextTokens?: number;
  hasReceipt: boolean;
  hasStepTelemetry?: boolean;
}): ContextFidelity {
  if (input.hasStepTelemetry) {
    return "Anchored (measured step telemetry)";
  }
  if (input.initContext && input.lastContextTokens && input.lastContextTokens > 0) {
    return "Anchored (init_context + stream)";
  }
  if (input.hasReceipt) return "Estimated (receipt + stream)";
  return "Estimated (stream only)";
}
