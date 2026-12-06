// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import {
  handleLinkEvent,
  installLinkInterceptor,
  internalPathForHref,
  linkIntent,
  type LinkDocument,
} from "./link-interceptor";

const SERVER = "http://192.168.7.99:3702";

function anchor(href: string): object {
  return { closest: () => ({ getAttribute: () => href }) };
}

function click(
  target: unknown,
  overrides: Partial<{
    button: number;
    metaKey: boolean;
    ctrlKey: boolean;
    shiftKey: boolean;
    defaultPrevented: boolean;
  }> = {},
) {
  return {
    button: 0,
    metaKey: false,
    ctrlKey: false,
    shiftKey: false,
    defaultPrevented: false,
    target,
    preventDefault: vi.fn(),
    stopPropagation: vi.fn(),
    ...overrides,
  };
}

describe("internalPathForHref", () => {
  it("reads route-relative hrefs (rows, in-content links)", () => {
    expect(internalPathForHref("/moct/issues", SERVER)).toBe("/moct/issues");
    expect(internalPathForHref("/moct/settings?tab=preferences", SERVER)).toBe(
      "/moct/settings?tab=preferences",
    );
  });

  it("reads absolute server-origin hrefs (settings menu shareable URLs)", () => {
    expect(
      internalPathForHref(`${SERVER}/moct/settings?tab=profile`, SERVER),
    ).toBe("/moct/settings?tab=profile");
  });

  it("rejects off-server URLs, schemes and non-routes", () => {
    expect(internalPathForHref("https://example.com/x", SERVER)).toBeNull();
    expect(internalPathForHref("mailto:a@b.c", SERVER)).toBeNull();
    expect(internalPathForHref("javascript:void(0)", SERVER)).toBeNull();
    expect(internalPathForHref("#section", SERVER)).toBeNull();
    expect(internalPathForHref("/moct/unknown-xyz", SERVER)).toBeNull();
    expect(internalPathForHref(`${SERVER}/moct/issues`, "")).toBeNull();
  });
});

describe("linkIntent", () => {
  it("maps plain, modifier and middle clicks", () => {
    expect(linkIntent({ button: 0, metaKey: false, ctrlKey: false, shiftKey: false })).toBe("push");
    expect(linkIntent({ button: 0, metaKey: true, ctrlKey: false, shiftKey: false })).toBe(
      "background-tab",
    );
    expect(linkIntent({ button: 0, metaKey: true, ctrlKey: false, shiftKey: true })).toBe(
      "foreground-tab",
    );
    expect(linkIntent({ button: 1, metaKey: false, ctrlKey: false, shiftKey: false })).toBe(
      "background-tab",
    );
  });
});

describe("handleLinkEvent", () => {
  it("pushes an internal click and stops the host leak", () => {
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    const event = click(anchor("/moct/issues"));
    handleLinkEvent(event, navigate, SERVER, false);
    expect(navigate.push).toHaveBeenCalledWith("/moct/issues");
    expect(event.preventDefault).toHaveBeenCalled();
    expect(event.stopPropagation).toHaveBeenCalled();
  });

  it("routes modifier and middle clicks to background tabs", () => {
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    handleLinkEvent(click(anchor("/moct/issues"), { ctrlKey: true }), navigate, SERVER, false);
    expect(navigate.openInNewTab).toHaveBeenCalledWith("/moct/issues", undefined, undefined);
    navigate.openInNewTab.mockClear();
    handleLinkEvent(click(anchor("/moct/issues")), navigate, SERVER, true);
    expect(navigate.openInNewTab).toHaveBeenCalledWith("/moct/issues", undefined, undefined);
  });

  it("never lets an app-handled click reach the host", () => {
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    const event = click(anchor("/moct/issues"), { defaultPrevented: true });
    handleLinkEvent(event, navigate, SERVER, false);
    expect(navigate.push).not.toHaveBeenCalled();
    expect(event.stopPropagation).toHaveBeenCalled();
  });

  it("leaves external links alone unless the app handled them", () => {
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    const untouched = click(anchor("https://example.com/x"));
    handleLinkEvent(untouched, navigate, SERVER, false);
    expect(navigate.push).not.toHaveBeenCalled();
    expect(untouched.stopPropagation).not.toHaveBeenCalled();
    const handled = click(anchor("https://example.com/x"), { defaultPrevented: true });
    handleLinkEvent(handled, navigate, SERVER, false);
    expect(handled.stopPropagation).toHaveBeenCalled();
  });

  it("ignores clicks outside anchors", () => {
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    const event = click({ closest: () => null });
    handleLinkEvent(event, navigate, SERVER, false);
    expect(navigate.push).not.toHaveBeenCalled();
    expect(event.stopPropagation).not.toHaveBeenCalled();
  });
});

describe("installLinkInterceptor", () => {
  function stubDoc(): LinkDocument & { handlers: Map<string, (e: never) => void> } {
    const handlers = new Map<string, (e: never) => void>();
    return {
      handlers,
      addEventListener: (type, listener) => {
        handlers.set(type, listener as (e: never) => void);
      },
      removeEventListener: (type) => {
        handlers.delete(type);
      },
    };
  }

  it("listens for click and auxclick and removes both", () => {
    const doc = stubDoc();
    const navigate = { push: vi.fn(), openInNewTab: vi.fn() };
    const remove = installLinkInterceptor(navigate, SERVER, doc);
    expect([...doc.handlers.keys()].sort()).toEqual(["auxclick", "click"]);
    remove();
    expect(doc.handlers.size).toBe(0);
  });
});
