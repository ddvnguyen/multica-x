import { describe, it, expect, beforeEach, afterEach } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { scaleKeyboardForZoom, useVisualViewportKeyboard } from "./use-visual-viewport-keyboard";

class FakeVisualViewport extends EventTarget {
  height: number;
  offsetTop = 0;
  scale = 1;
  constructor(height: number) {
    super();
    this.height = height;
  }
  resize(next: Partial<Pick<FakeVisualViewport, "height" | "offsetTop" | "scale">>) {
    Object.assign(this, next);
    this.dispatchEvent(new Event("resize"));
  }
}

/** documentElement.clientHeight, which jsdom does not lay out for real. */
function setLayoutHeight(height: number) {
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    value: height,
  });
}

describe("useVisualViewportKeyboard", () => {
  let vv: FakeVisualViewport;
  let input: HTMLInputElement;

  const focusComposer = () => act(() => input.focus());
  const blurComposer = () => act(() => input.blur());
  /** Mount the hook first: the baseline is captured from focusin listeners. */
  const mount = () => renderHook(() => useVisualViewportKeyboard());
  const mountFocused = () => {
    const view = mount();
    focusComposer();
    return view;
  };

  beforeEach(() => {
    // iOS Safari shrinks window.innerHeight together with the visual
    // viewport when the keyboard opens, so the hook must key off the stable
    // documentElement.clientHeight. Model that worst case: innerHeight
    // always mirrors the visual viewport height.
    setLayoutHeight(800);
    vv = new FakeVisualViewport(800);
    Object.defineProperty(window, "innerHeight", {
      configurable: true,
      get: () => vv.height,
    });
    Object.defineProperty(window, "visualViewport", {
      configurable: true,
      value: vv,
    });
    input = document.createElement("input");
    input.type = "text";
    document.body.appendChild(input);
  });

  afterEach(() => {
    input.remove();
    Reflect.deleteProperty(document.documentElement, "clientHeight");
    Reflect.deleteProperty(window, "innerHeight");
    Reflect.deleteProperty(window, "visualViewport");
  });

  it("reports null while the visual viewport matches the layout viewport", () => {
    const { result } = mountFocused();
    expect(result.current).toBeNull();
  });

  it("does not engage without an editable focus", () => {
    const { result } = mount();
    act(() => vv.resize({ height: 500 }));
    expect(result.current).toBeNull();
  });

  it("ignores small browser-chrome height changes below the keyboard threshold", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 740 }));
    expect(result.current).toBeNull();
  });

  it("reports geometry when the keyboard shrinks only the visual viewport (resizes-visual)", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500 }));
    expect(result.current).toEqual({ occludedBottom: 300, viewportHeight: 500 });
  });

  it("reports geometry when the keyboard shrinks the layout viewport too (resizes-content)", () => {
    const { result } = mountFocused();
    // Android Chrome / WebViews with `interactive-widget=resizes-content`:
    // clientHeight shrinks with the keyboard, so the live gap is ~0 and only
    // the focus baseline can tell that a keyboard opened.
    act(() => {
      setLayoutHeight(500);
      vv.resize({ height: 500 });
    });
    expect(result.current).toEqual({ occludedBottom: 0, viewportHeight: 500 });
  });

  it("keeps viewportHeight while a pan moves the occluded bottom", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500, offsetTop: 120 }));
    expect(result.current).toEqual({ occludedBottom: 180, viewportHeight: 500 });
  });

  it("still reports the keyboard after a full iOS pan (occludedBottom 0)", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500, offsetTop: 300 }));
    expect(result.current).toEqual({ occludedBottom: 0, viewportHeight: 500 });
  });

  it("returns to null when the keyboard closes", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500 }));
    act(() => vv.resize({ height: 800, offsetTop: 0 }));
    expect(result.current).toBeNull();
  });

  it("clears when the editable loses focus", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500 }));
    expect(result.current).not.toBeNull();
    blurComposer();
    expect(result.current).toBeNull();
  });

  it("keeps the focus baseline when focus moves between editables", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500 }));
    const second = document.createElement("textarea");
    document.body.appendChild(second);
    act(() => second.focus());
    // The keyboard never closed: the shrunken height must not become the
    // new baseline just because a different editable now has focus.
    expect(result.current).toEqual({ occludedBottom: 300, viewportHeight: 500 });
    second.remove();
  });

  it("re-captures the baseline once the viewport has recovered", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 500 }));
    blurComposer();
    act(() => vv.resize({ height: 800, offsetTop: 0 }));
    focusComposer();
    act(() => vv.resize({ height: 450 }));
    expect(result.current).toEqual({ occludedBottom: 350, viewportHeight: 450 });
  });

  it("ignores pinch-zoom (scale != 1)", () => {
    const { result } = mountFocused();
    act(() => vv.resize({ height: 400, scale: 2 }));
    expect(result.current).toBeNull();
  });

  it("supports browsers without visualViewport", () => {
    Reflect.deleteProperty(window, "visualViewport");
    const { result } = mount();
    expect(result.current).toBeNull();
  });
});

describe("scaleKeyboardForZoom", () => {
  const geometry = { occludedBottom: 300, viewportHeight: 500 };

  it("passes the geometry through at normal size", () => {
    expect(scaleKeyboardForZoom(geometry, 100)).toBe(geometry);
  });

  it("divides by the zoom factor the app shell applies", () => {
    // zoom multiplies lengths, so 280 real px of occlusion is 224 CSS px at 125%.
    expect(scaleKeyboardForZoom({ occludedBottom: 280, viewportHeight: 280 }, 125)).toEqual({
      occludedBottom: 224,
      viewportHeight: 224,
    });
  });

  it("passes null through", () => {
    expect(scaleKeyboardForZoom(null, 125)).toBeNull();
  });
});
