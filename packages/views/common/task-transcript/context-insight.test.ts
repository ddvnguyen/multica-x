import { describe, expect, it } from "vitest";
import {
  buildContextBrowser,
  buildContextComposition,
  buildContextEvolution,
  buildTelemetryEvolution,
  estimateTokens,
  fidelityBadge,
  parseInitContext,
} from "./context-insight";

describe("context-insight", () => {
  it("estimates tokens", () => {
    expect(estimateTokens("")).toBe(0);
    expect(estimateTokens("abcd")).toBe(1);
  });

  it("parses init_context safely", () => {
    expect(parseInitContext(null)).toBeNull();
    expect(parseInitContext({ parts: [{ part: "instructions", tokens: 10 }], band: { min: 20000, max: 30000 } })!.parts).toHaveLength(1);
  });

  it("builds composition from init_context", () => {
    const ic = parseInitContext({ parts: [{ part: "instructions", tokens: 100 }, { part: "memory", tokens: 50, entries: [{ id: "m1", type: "decision", title: "t", body: "b" }] }] });
    const cats = buildContextComposition({ initContext: ic, receiptTokens: {} });
    const sys = cats.find((c) => c.key === "system")?.tokens;
    const mem = cats.find((c) => c.key === "memory")?.tokens;
    expect(sys).toBe(100);
    expect(mem).toBe(50);
  });

  it("band is object", () => {
    const ic = parseInitContext({ parts: [], band: { min: 20000, max: 30000 }, in_band: true });
    expect(ic?.band && !Array.isArray(ic.band)).toBe(true);
    expect(ic?.in_band).toBe(true);
  });

  it("falls back to receipt tokens", () => {
    const cats = buildContextComposition({ initContext: null, receiptTokens: { skills: 40 } });
    expect(cats.find((c) => c.key === "skills")?.tokens).toBe(40);
  });

  it("fidelity badge anchored", () => {
    const ic = parseInitContext({ parts: [{ kind: "system", tokens: 10 }] });
    expect(fidelityBadge({ initContext: ic, lastContextTokens: 100, hasReceipt: true })).toBe(
      "Anchored (init_context + stream)",
    );
  });

  it("fidelity badge stream only", () => {
    expect(fidelityBadge({ initContext: null, lastContextTokens: 0, hasReceipt: false })).toBe(
      "Estimated (stream only)",
    );
  });

  it("builds evolution points", () => {
    const ic = parseInitContext({ parts: [{ kind: "system", tokens: 10 }] });
    const pts = buildContextEvolution({ steps: [{ seq: 1, text: "hello", kind: "text" }], initContext: ic, lastContextTokens: 20 });
    expect(pts.length).toBe(1);
    expect(pts[0]!.total).toBeGreaterThan(0);
  });

  it("builds browser items", () => {
    const ic = parseInitContext({ parts: [{ part: "memory", tokens: 5, entries: [{ id: "m1", type: "decision", title: "t", body: "body" }] }] });
    const items = buildContextBrowser({ initContext: ic, steps: [{ seq: 1, truncated: true }], toolDetailsHidden: false });
    expect(items.length).toBeGreaterThan(0);
  });

  it("toolDetailsHidden omits raw", () => {
    const ic = parseInitContext({ parts: [{ part: "tools", tokens: 5 }] });
    const items = buildContextBrowser({ initContext: ic, steps: [{ seq: 1, tool: "bash", truncated: true }], toolDetailsHidden: true });
    // truncated items omitted when hidden
    expect(items.every((i) => !i.label.includes("truncated"))).toBe(true);
  });

  it("anchors evolution to measured telemetry", () => {
    const pts = buildTelemetryEvolution([
      { seq: 1, event_kind: "assistant", input_tokens: 100, output_tokens: 20, cache_read_tokens: 500, cache_write_tokens: 50, context_tokens: 650, duration_ms: 1200 },
      { seq: 2, event_kind: "compaction", input_tokens: 600, output_tokens: 10, context_tokens: 640, duration_ms: 300 },
    ]);
    expect(pts).toEqual([
      { seq: 1, total: 650, delta: 670 },
      { seq: 2, total: 640, delta: 610 },
    ]);
  });

  it("telemetry evolution is empty without rows", () => {
    expect(buildTelemetryEvolution([])).toEqual([]);
  });
});