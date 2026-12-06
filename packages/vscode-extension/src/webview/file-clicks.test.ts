import { describe, expect, it, vi } from "vitest";

vi.mock("./bridge", () => ({ post: vi.fn() }));

import { post } from "./bridge";
import { installFilePathClicks, looksLikeFileRef } from "./file-clicks";

describe("looksLikeFileRef", () => {
  it("accepts paths with slashes, extensions, and line suffixes", () => {
    expect(looksLikeFileRef("src/host/panels.ts")).toBe(true);
    expect(looksLikeFileRef("src/host/panels.ts:42")).toBe(true);
    expect(looksLikeFileRef("src/host/panels.ts:42:7")).toBe(true);
    expect(looksLikeFileRef("packages/foo/Makefile")).toBe(false);
  });

  it("rejects prose code spans", () => {
    expect(looksLikeFileRef("README")).toBe(false);
    expect(looksLikeFileRef("hello world")).toBe(false);
    expect(looksLikeFileRef("")).toBe(false);
    expect(looksLikeFileRef("M-123")).toBe(false);
  });
});

describe("installFilePathClicks", () => {
  it("posts open-file for code-span path clicks", () => {
    const posted = post as unknown as ReturnType<typeof vi.fn>;
    posted.mockClear();
    const code = { textContent: "src/host/panels.ts:42", closest: (selector: string) => (selector === "code" ? code : null) };
    const listeners = new Map<string, (event: unknown) => void>();
    const doc = {
      addEventListener: (name: string, listener: (event: unknown) => void) => {
        listeners.set(name, listener);
      },
      removeEventListener: (name: string) => {
        listeners.delete(name);
      },
    };
    const remove = installFilePathClicks(doc);
    let stopped = false;
    let prevented = false;
    listeners.get("click")?.({
      target: { closest: () => code },
      stopPropagation: () => {
        stopped = true;
      },
      preventDefault: () => {
        prevented = true;
      },
    });
    expect(posted).toHaveBeenCalledWith({ kind: "open-file", path: "src/host/panels.ts:42" });
    expect(stopped).toBe(true);
    expect(prevented).toBe(true);
    remove();
    expect(listeners.size).toBe(0);
  });

  it("ignores clicks outside code spans", () => {
    const posted = post as unknown as ReturnType<typeof vi.fn>;
    posted.mockClear();
    const doc = {
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    };
    installFilePathClicks(doc);
    const onClick = (doc.addEventListener as ReturnType<typeof vi.fn>).mock.calls[0]?.[1] as (event: unknown) => void;
    onClick({ target: { closest: () => null }, stopPropagation: vi.fn(), preventDefault: vi.fn() });
    expect(posted).not.toHaveBeenCalled();
  });
});
