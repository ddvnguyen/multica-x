import { describe, it, expect, beforeEach, afterEach } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { useCommentComposerStore } from "@multica/core/issues/stores";
import { useStickyComposer } from "./use-sticky-composer";

// The preference is the whole answer now; these tests move the viewport only to
// prove the pinning no longer depends on it.
const DESKTOP_WIDTH = 1280;
const PHONE_WIDTH = 390;

function setViewportWidth(width: number) {
  Object.defineProperty(window, "innerWidth", { configurable: true, value: width });
}

describe("useStickyComposer", () => {
  beforeEach(() => {
    useCommentComposerStore.setState({ sticky: true });
    setViewportWidth(DESKTOP_WIDTH);
  });

  afterEach(() => {
    useCommentComposerStore.setState({ sticky: true });
    setViewportWidth(DESKTOP_WIDTH);
  });

  it("pins the composer when the preference is on and the viewport has room", () => {
    const { result } = renderHook(() => useStickyComposer());

    expect(result.current).toBe(true);
  });

  it("does not pin when the preference is off", () => {
    useCommentComposerStore.setState({ sticky: false });

    const { result } = renderHook(() => useStickyComposer());

    expect(result.current).toBe(false);
  });

  // A phone is a screen the Owner wants the pin on (Samsung S23): the launcher
  // clearance is handled where the composer is placed, not by unpinning it.
  it("pins on a phone too — the preference is not narrowed by the viewport", () => {
    setViewportWidth(PHONE_WIDTH);

    const { result } = renderHook(() => useStickyComposer());

    expect(result.current).toBe(true);
  });

  it("still does not pin on a phone when the preference is off", () => {
    setViewportWidth(PHONE_WIDTH);
    useCommentComposerStore.setState({ sticky: false });

    const { result } = renderHook(() => useStickyComposer());

    expect(result.current).toBe(false);
  });

  it("follows the preference when the viewport changes", () => {
    const { result } = renderHook(() => useStickyComposer());
    expect(result.current).toBe(true);

    setViewportWidth(PHONE_WIDTH);
    expect(result.current).toBe(true);

    act(() => useCommentComposerStore.setState({ sticky: false }));
    expect(result.current).toBe(false);
  });
});
