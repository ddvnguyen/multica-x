// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { apply, inject } from "../src/index";
import type { DshExternalWriters, DshHostContext, DshHttpRoute, DshUpgradeRoute } from "../src/dsh";

const CONFIG = { serverUrl: "https://multica.example.com", token: "pat-secret" };

function host(overrides: Partial<DshHostContext> = {}): DshHostContext {
  return {
    effect: vi.fn((fn: () => (() => void) | void) => {
      fn();
    }),
    webServer: {
      register: (_route: DshHttpRoute) => () => {},
      registerUpgrade: (_route: DshUpgradeRoute) => () => {},
    },
    ...overrides,
  };
}

describe("host face registration", () => {
  it("declares only services every dsh release provides", () => {
    expect(Array.isArray(inject)).toBe(true);
    expect([...inject]).toEqual(["webServer", "connection"]);
  });

  it("activates and serves routes when the host has no externalWriters service", () => {
    const ctx = host();
    expect(() => apply(ctx, CONFIG)).not.toThrow();
    expect(ctx.effect).toHaveBeenCalledTimes(1);
  });

  it("reads externalWriters through ctx.get and registers the delegate", () => {
    const register = vi.fn(() => () => {});
    const writers: DshExternalWriters = { register };
    const ctx = host({ get: (name) => (name === "externalWriters" ? writers : undefined) });

    apply(ctx, CONFIG);

    expect(register).toHaveBeenCalledTimes(1);
    expect(ctx.effect).toHaveBeenCalledTimes(2);
  });

  it("does not register a delegate when the server is unconfigured", () => {
    const register = vi.fn(() => () => {});
    const ctx = host({ get: (name) => (name === "externalWriters" ? { register } : undefined) });

    apply(ctx, {});

    expect(register).not.toHaveBeenCalled();
  });
});
