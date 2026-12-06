// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { ClickedAnchor, ClickModifiers } from "./link-capture";
import { captureLinkClick, isCapturableHref, resolvePath } from "./link-capture";

/**
 * The preload-leak capture (M-741 slice 2 review): every internal click must
 * resolve to an in-app navigation, and every external or opted-out click
 * must pass through untouched. `serverUrl` is the deployment under test.
 */
const SERVER = "http://192.168.7.99:3702/moct";
const SLUG = "moct";

const plain: ClickModifiers = {
  button: 0,
  metaKey: false,
  ctrlKey: false,
  shiftKey: false,
  defaultPrevented: false,
};

function anchor(href: string, extra?: Partial<ClickedAnchor>): ClickedAnchor {
  return { href, target: "", download: false, ...extra };
}

describe("resolvePath", () => {
  it("resolves the row forms the side bar renders", () => {
    expect(resolvePath(`/${SLUG}/inbox`, SERVER)).toBe(`/${SLUG}/inbox`);
    expect(resolvePath(`/${SLUG}/issues`, SERVER)).toBe(`/${SLUG}/issues`);
    expect(resolvePath(`/${SLUG}/issues/M-93`, SERVER)).toBe(`/${SLUG}/issues/M-93`);
  });

  it("resolves the absolute server-origin hrefs the settings menu renders", () => {
    expect(resolvePath(`${SERVER}/settings?tab=preferences`, SERVER)).toBe(
      `/moct/settings?tab=preferences`,
    );
  });

  it("rejects another origin, even one that shares the path", () => {
    expect(resolvePath("http://127.0.0.1:8096/moct/issues", SERVER)).toBeNull();
    expect(resolvePath("https://example.com/moct/issues", SERVER)).toBeNull();
  });

  it("rejects protocol-relative and non-navigating hrefs", () => {
    expect(resolvePath("//other.example/moct/issues", SERVER)).toBeNull();
    expect(resolvePath("#comment-1", SERVER)).toBeNull();
    expect(resolvePath("javascript:void(0)", SERVER)).toBeNull();
    expect(resolvePath("", SERVER)).toBeNull();
  });

  it("rejects paths no tab can show", () => {
    expect(resolvePath("/moct/unknown-page", SERVER)).toBeNull();
    expect(resolvePath("https://example.com/other", SERVER)).toBeNull();
  });
});

describe("isCapturableHref", () => {
  it("matches the row and settings forms, nothing external", () => {
    expect(isCapturableHref(`/${SLUG}/issues`, SERVER)).toBe(true);
    expect(isCapturableHref(`${SERVER}/settings?tab=appearance`, SERVER)).toBe(true);
    expect(isCapturableHref("https://example.com/x", SERVER)).toBe(false);
  });
});

describe("captureLinkClick", () => {
  it("captures a plain primary click as a push", () => {
    const captured = captureLinkClick(anchor(`/${SLUG}/issues`), plain, SERVER);
    expect(captured).toEqual({ href: `/${SLUG}/issues`, intent: "push", handled: false });
  });

  it("captures a settings menu query change as a push", () => {
    const captured = captureLinkClick(
      anchor(`${SERVER}/settings?tab=appearance`),
      plain,
      SERVER,
    );
    expect(captured?.intent).toBe("push");
    expect(captured?.href).toBe("/moct/settings?tab=appearance");
  });

  it("routes modifier and middle clicks as tab opens, never a push", () => {
    const modified: ClickModifiers = { ...plain, metaKey: true };
    expect(captureLinkClick(anchor(`/${SLUG}/issues/M-93`), modified, SERVER)?.intent).toBe(
      "background-tab",
    );
    const foreground: ClickModifiers = { ...plain, ctrlKey: true, shiftKey: true };
    expect(captureLinkClick(anchor(`/${SLUG}/issues/M-93`), foreground, SERVER)?.intent).toBe(
      "foreground-tab",
    );
    const middle: ClickModifiers = { ...plain, button: 1 };
    expect(captureLinkClick(anchor(`/${SLUG}/issues`), middle, SERVER)?.intent).toBe(
      "background-tab",
    );
  });

  it("hides an app-cancelled click from the preload without navigating twice", () => {
    const cancelled: ClickModifiers = { ...plain, defaultPrevented: true };
    expect(captureLinkClick(anchor(`/${SLUG}/issues`), cancelled, SERVER)).toEqual({
      href: `/${SLUG}/issues`,
      intent: "push",
      handled: true,
    });
  });

  it("passes external, opted-out and non-left clicks through", () => {
    expect(captureLinkClick(anchor("https://example.com/x"), plain, SERVER)).toBeNull();
    expect(captureLinkClick(anchor(`/${SLUG}/issues`, { download: true }), plain, SERVER)).toBeNull();
    expect(
      captureLinkClick(anchor(`/${SLUG}/issues`, { target: "_blank" }), plain, SERVER),
    ).toBeNull();
    expect(
      captureLinkClick(anchor(`/${SLUG}/issues`), { ...plain, button: 2 }, SERVER),
    ).toBeNull();
    expect(captureLinkClick(null, plain, SERVER)).toBeNull();
  });

  it("leaves a bare shift-click alone", () => {
    const shift: ClickModifiers = { ...plain, shiftKey: true };
    expect(captureLinkClick(anchor(`/${SLUG}/issues`), shift, SERVER)).toBeNull();
  });
});
