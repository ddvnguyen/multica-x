import { describe, expect, it } from "vitest";
import {
  buildContextBrowser,
  buildContextComposition,
  buildContextEvolution,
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
    expect(parseInitContext({ parts: [{ kind: "system", tokens: 10 }] })!.parts).toHaveLength(1);
  });

  it("builds composition from init_context", () => {
    const ic = parseInitContext({ parts: [{ kind: "system", tokens: 100 }, { kind: "memory", tokens: 50 }] });
    const cats = buildContextComposition({ initContext: ic, receiptTokens: {}, stepTokens: 0 });
    const sys = cats.find((c) => c.key === "system")?.tokens;
    const mem = cats.find((c) => c.key === "memory")?.tokens;
    expect(sys).toBe(100);
    expect(mem).toBe(50);
  });

  it("falls back to receipt tokens", () => {
    const cats = buildContextComposition({ initContext: null, receiptTokens: { skills: 40 }, stepTokens: 0 });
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
    const ic = parseInitContext({ parts: [{ kind: "memory", tokens: 5, entries: [{ id: "m1", tokens: 5 }] }] });
    const items = buildContextBrowser({ initContext: ic, steps: [{ seq: 1, truncated: true }], toolDetailsHidden: false });
    expect(items.length).toBeGreaterThan(0);
  });
});