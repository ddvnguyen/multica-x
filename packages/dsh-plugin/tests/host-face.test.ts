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
  // Real Cordis contexts throw on a direct read of an undeclared service on
  // the root context; the service is only readable inside the child scope
  // opened with `ctx.inject(["externalWriters"], …)`.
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
    expect(() => apply(ctx, CONFIG)).not.toThrow();
    expect(ctx.effect).toHaveBeenCalledTimes(1);
  });

  it("activates without registering when the externalWriters scope never fires", () => {
    // A host without the service never runs the inject callback.
    const injectFn = vi.fn(() => undefined);
    const ctx = host({ inject: injectFn });

    expect(() => apply(ctx, CONFIG)).not.toThrow();

    expect(injectFn).toHaveBeenCalledTimes(1);
    expect(injectFn).toHaveBeenCalledWith(["externalWriters"], expect.any(Function));
    expect(ctx.effect).toHaveBeenCalledTimes(1);
  });

  it("registers the delegate when externalWriters is provided after apply (late provision)", () => {
    const register = vi.fn(() => () => {});
    const writers: DshExternalWriters = { register };
    let onService: ((scope: DshHostContext & { readonly externalWriters: DshExternalWriters }) => void) | undefined;
    const injectFn = vi.fn(
      (
        _names: readonly string[],
        callback: (scope: DshHostContext & { readonly externalWriters: DshExternalWriters }) => void,
      ) => {
        onService = callback;
      },
    );
    const ctx = host({ inject: injectFn });

    apply(ctx, CONFIG);

    // Not yet provided: nothing registered, but the transport is live.
    expect(register).not.toHaveBeenCalled();
    expect(ctx.effect).toHaveBeenCalledTimes(1);
    if (onService === undefined) throw new Error("apply did not open the externalWriters scope");

    // The service appears later; Cordis fires the scope callback with a child
    // context that can read `externalWriters`.
    const scope = {
      effect: vi.fn((fn: () => (() => void) | void) => {
        fn();
      }),
      externalWriters: writers,
    } as unknown as DshHostContext & { readonly externalWriters: DshExternalWriters };
    onService(scope);

    expect(register).toHaveBeenCalledTimes(1);
    expect(scope.effect).toHaveBeenCalledTimes(1);
  });

  it("does not open the externalWriters scope when the server is unconfigured", () => {
    const injectFn = vi.fn(() => undefined);
    const ctx = host({ inject: injectFn });

    apply(ctx, {});

    expect(injectFn).not.toHaveBeenCalled();
  });
});
