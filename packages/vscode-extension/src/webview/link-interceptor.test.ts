// @vitest-environment node
import { describe, expect, it } from "vitest";
import { isInternalWebviewHref, isReroutableClick, toWorkspacePath } from "./link-interceptor";

const SERVER = "http://192.168.7.99:3702";
const SLUG = "moct";

describe("toWorkspacePath", () => {
  it("keeps route-relative hrefs as-is", () => {
    expect(toWorkspacePath("/moct/issues", SERVER, SLUG)).toBe("/moct/issues");
    expect(toWorkspacePath("/moct/settings?tab=preferences", SERVER, SLUG)).toBe(
      "/moct/settings?tab=preferences",
    );
  });

  it("leaves a path parseRoute already accepts untouched", () => {
    // `/issues/M-1` parses without a slug (finds "issues" anywhere), so the
    // adapter routes it directly; only a truly bare legacy tail gets scoped.
    expect(toWorkspacePath("/issues/M-1", SERVER, SLUG)).toBe("/issues/M-1");
  });

  it("accepts absolute URLs on the panel's own origin", () => {
    expect(toWorkspacePath(`${SERVER}/moct/settings?tab=appearance`, SERVER, SLUG)).toBe(
      "/moct/settings?tab=appearance",
    );
  });

  it("rejects foreign origins, other schemes and hash-only hrefs", () => {
    expect(toWorkspacePath("https://github.com/x/y", SERVER, SLUG)).toBeNull();
    expect(toWorkspacePath("mailto:a@b.c", SERVER, SLUG)).toBeNull();
    expect(toWorkspacePath("#section", SERVER, SLUG)).toBeNull();
    expect(toWorkspacePath("", SERVER, SLUG)).toBeNull();
  });

  it("rejects backend paths: downloads and uploads are never tabs", () => {
    expect(toWorkspacePath("/api/attachments/abc/download", SERVER, SLUG)).toBeNull();
    expect(toWorkspacePath(`${SERVER}/api/attachments/abc/download`, SERVER, SLUG)).toBeNull();
    expect(toWorkspacePath(`${SERVER}/uploads/2026/x.pdf`, SERVER, SLUG)).toBeNull();
  });

  it("rejects absolute URLs when no server origin is known", () => {
    expect(toWorkspacePath(`${SERVER}/moct/issues`, "", SLUG)).toBeNull();
    // Relative hrefs need no origin.
    expect(toWorkspacePath("/moct/issues", "", SLUG)).toBe("/moct/issues");
  });
});

describe("isInternalWebviewHref", () => {
  it("treats board, issue and settings hrefs as internal", () => {
    expect(isInternalWebviewHref("/moct/issues", SERVER, SLUG)).toBe(true);
    expect(isInternalWebviewHref("/moct/issues/M-93", SERVER, SLUG)).toBe(true);
    expect(isInternalWebviewHref("/moct/settings?tab=preferences", SERVER, SLUG)).toBe(true);
    expect(isInternalWebviewHref(`${SERVER}/moct/settings?tab=appearance`, SERVER, SLUG)).toBe(true);
    expect(isInternalWebviewHref("/moct/projects", SERVER, SLUG)).toBe(true);
    expect(isInternalWebviewHref("/issues/M-1", SERVER, SLUG)).toBe(true);
  });

  it("leaves external, attachment and unknown pages to the host", () => {
    expect(isInternalWebviewHref("https://github.com/x/y", SERVER, SLUG)).toBe(false);
    expect(isInternalWebviewHref("/api/attachments/abc/download", SERVER, SLUG)).toBe(false);
    expect(isInternalWebviewHref(`${SERVER}/api/attachments/abc/download`, SERVER, SLUG)).toBe(false);
    expect(isInternalWebviewHref("/moct/nope", SERVER, SLUG)).toBe(false);
  });
});

describe("isReroutableClick", () => {
  it("reroutes plain, modified and middle clicks, not right-clicks", () => {
    expect(isReroutableClick({ button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false })).toBe(true);
    expect(isReroutableClick({ button: 0, metaKey: true, ctrlKey: false, shiftKey: false, altKey: false })).toBe(true);
    expect(isReroutableClick({ button: 0, metaKey: false, ctrlKey: true, shiftKey: true, altKey: false })).toBe(true);
    expect(isReroutableClick({ button: 1, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false })).toBe(true);
    expect(isReroutableClick({ button: 2, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false })).toBe(false);
    expect(isReroutableClick({ button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: true })).toBe(false);
  });
});
