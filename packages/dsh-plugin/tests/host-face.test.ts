// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { apply, inject } from "../src/index";
import type { DshExternalWriters, DshHostContext, DshHttpRoute, DshUpgradeRoute } from "../src/dsh";

const CONFIG = { serverUrl: "https://multica.example.com", token: "pat-secret" };

function host(overrides: Partial<DshHostContext> = {}): DshHostContext {
  const ctx = {
    effect: vi.fn((fn: () => (() => void) | void) => {
      fn();
    }),
    webServer: {
      register: (_route: DshHttpRoute) => () => {},
      registerUpgrade: (_route: DshUpgradeRoute) => () => {},
    },
    ...overrides,
  } as DshHostContext;
  // Real Cordis contexts throw on a direct read of an undeclared service; the
  // context also has no `ctx.get` method (the registry is `ctx.reflect`).
  Object.defineProperty(ctx, "externalWriters", {
    configurable: true,
    get() {
      throw new Error('cannot get property "externalWriters" without inject');
    },
  });
  return ctx;
}

describe("host face registration", () => {
  it("declares only services every dsh release provides", () => {
    expect(Array.isArray(inject)).toBe(true);
    expect([...inject]).toEqual(["webServer", "connection", "connection.authentication"]);
  });

  it("activates and serves routes when the host has no externalWriters service", () => {
    const ctx = host();
    expect("get" in ctx).toBe(false);
    expect(() => apply(ctx, CONFIG)).not.toThrow();
    expect(ctx.effect).toHaveBeenCalledTimes(1);
  });

  it("reads externalWriters through ctx.reflect.get and registers the delegate", () => {
    const register = vi.fn(() => () => {});
    const writers: DshExternalWriters = { register };
    const get = vi.fn((name: string) => (name === "externalWriters" ? writers : undefined));
    const ctx = host({ reflect: { get } });

    apply(ctx, CONFIG);

    expect(get).toHaveBeenCalledWith("externalWriters");
    expect(register).toHaveBeenCalledTimes(1);
    expect(ctx.effect).toHaveBeenCalledTimes(2);
  });

  it("does not register a delegate when the server is unconfigured", () => {
    const register = vi.fn(() => () => {});
    const ctx = host({ reflect: { get: (name) => (name === "externalWriters" ? { register } : undefined) } });

    apply(ctx, {});

    expect(register).not.toHaveBeenCalled();
  });
});
