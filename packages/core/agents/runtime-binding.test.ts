import { describe, expect, it } from "vitest";
import { isAgentRunnable, isAgentRuntimeBound } from "./runtime-binding";

describe("isAgentRuntimeBound", () => {
  it("accepts a bound response from new and old servers", () => {
    expect(
      isAgentRuntimeBound({ runtime_id: "runtime-1", runtime_bound: true }),
    ).toBe(true);
    expect(isAgentRuntimeBound({ runtime_id: "runtime-1" })).toBe(true);
  });

  it("rejects explicit and legacy unbound responses", () => {
    expect(
      isAgentRuntimeBound({ runtime_id: "", runtime_bound: false }),
    ).toBe(false);
    expect(isAgentRuntimeBound({ runtime_id: "" })).toBe(false);
  });

  it("fails closed when additive and legacy signals disagree", () => {
    expect(
      isAgentRuntimeBound({ runtime_id: "runtime-1", runtime_bound: false }),
    ).toBe(false);
    expect(
      isAgentRuntimeBound({ runtime_id: "", runtime_bound: true }),
    ).toBe(false);
  });

  it("fails closed for partial legacy payloads", () => {
    expect(
      isAgentRuntimeBound({
        runtime_id: undefined as unknown as string,
        runtime_bound: true,
      }),
    ).toBe(false);
  });
});

describe("isAgentRunnable", () => {
  const role = { subtype: "role", runtime_id: "", runtime_bound: false } as const;
  const plain = { subtype: undefined, runtime_id: "", runtime_bound: false } as const;
  const bound = { subtype: undefined, runtime_id: "runtime-1", runtime_bound: true } as const;

  it("lets an unbound Role through when the flag is on", () => {
    expect(isAgentRunnable(role, true)).toBe(true);
  });

  it("keeps a flag-off Role on the plain-Agent path", () => {
    expect(isAgentRunnable(role, false)).toBe(false);
  });

  it("blocks a plain unbound Agent with the flag on or off", () => {
    expect(isAgentRunnable(plain, true)).toBe(false);
    expect(isAgentRunnable(plain, false)).toBe(false);
  });

  it("accepts a bound Agent regardless of the flag", () => {
    expect(isAgentRunnable(bound, true)).toBe(true);
    expect(isAgentRunnable(bound, false)).toBe(true);
  });

  it("lets the Role exemption win over an explicit runtime_bound:false", () => {
    expect(isAgentRunnable({ ...role, runtime_bound: false }, true)).toBe(true);
  });
});
