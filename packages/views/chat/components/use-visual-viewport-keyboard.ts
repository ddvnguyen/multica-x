"use client";

import { useEffect, useState, type RefObject } from "react";

/** Geometry of the visual viewport while the mobile soft keyboard is up. */
export interface VisualViewportKeyboard {
  /**
   * Distance (px) from the bottom edge of the box the overlay is positioned
   * in (the layout viewport unless an overlay ref is given) up to the visual
   * viewport's bottom edge. A bottom-anchored overlay offset by this much
   * sits exactly on the visible bottom edge, wherever the browser has
   * panned the page.
   */
  occludedBottom: number;
  /**
   * Visible height (px) of that box — the tallest an overlay can be and stay
   * on screen.
   */
  viewportHeight: number;
}

/**
 * iOS Safari's chrome expanding/collapsing also shrinks the visual viewport
 * by a few tens of px; only gaps at least this tall are treated as a
 * keyboard. Every mobile keyboard is well above this.
 */
const KEYBOARD_MIN_PX = 100;

/**
 * Input types that raise a soft keyboard. Focusing a checkbox, radio or file
 * input must not count as "the keyboard may be opening": it would pin the page
 * to a keyboard geometry that never comes.
 */
const KEYBOARD_INPUT_TYPES = new Set([
  "",
  "text",
  "search",
  "email",
  "number",
  "password",
  "tel",
  "url",
]);

/** Whether a focus target is something the soft keyboard opens for. */
function isKeyboardTarget(target: EventTarget | null): target is HTMLElement {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  if (target.tagName === "TEXTAREA") return true;
  return (
    target.tagName === "INPUT" &&
    KEYBOARD_INPUT_TYPES.has((target as HTMLInputElement).type)
  );
}

/** Heights when an editable last took focus, before the keyboard opened. */
interface ViewportBaseline {
  visualHeight: number;
  layoutHeight: number;
}

/**
 * Converts keyboard geometry into the coordinates of the app shell's
 * `zoom`ed subtree (Appearance → UI scaling). `zoom` multiplies every length
 * a descendant writes while `position: fixed` still resolves against the real
 * viewport, so a bottom-anchored overlay must divide its offsets by the scale
 * to land on the visible edge.
 */
export function scaleKeyboardForZoom(
  keyboard: VisualViewportKeyboard | null,
  uiScale: number,
): VisualViewportKeyboard | null {
  if (!keyboard || uiScale === 100) return keyboard;
  const scale = uiScale / 100;
  return {
    occludedBottom: keyboard.occludedBottom / scale,
    viewportHeight: keyboard.viewportHeight / scale,
  };
}

/**
 * Reports visual-viewport geometry while the soft keyboard is open, null
 * otherwise (desktop, keyboard closed, pinch-zoomed, or no API).
 *
 * Mobile browsers disagree on what the keyboard resizes, but the visual
 * viewport always shrinks and, on iOS, pans to keep the caret visible. A
 * bottom-anchored overlay therefore needs BOTH numbers: the pan makes
 * "distance to the visible bottom" differ from the keyboard's height, and
 * the shrunken height bounds how tall the overlay may stay.
 *
 * Detection is focus-aware and baseline-based because browsers disagree on
 * what resizes:
 * - iOS Safari (`resizes-visual`) keeps `documentElement.clientHeight` and
 *   shrinks only `visualViewport.height`, so the *visual* viewport is the one
 *   that shrinks.
 * - Android Chrome and most WebViews (`resizes-content`) shrink the layout
 *   viewport together with the keyboard, so comparing the current layout
 *   height against itself reads a ~0 gap exactly when the keyboard is up.
 *   Both heights are compared against the values captured when the editable
 *   took focus instead.
 *
 * A keyboard is assumed only while an editable element is focused: browser
 * chrome changes (URL bar collapsing) shrink the visual viewport too, but
 * they happen without focus and stay below the threshold anyway.
 *
 * The layout height baseline must be documentElement.clientHeight, not
 * window.innerHeight: iOS Safari shrinks innerHeight together with the
 * visual viewport when the keyboard opens (observed 547 -> 385 on iOS
 * 17.5), which would make an innerHeight-based keyboard measure read near
 * zero exactly when the keyboard is up.
 *
 * Pass `overlayRef` for an absolutely positioned overlay: its geometry is then
 * measured against the overlay's containing block, which inside the app shell
 * stops short of the layout viewport by the safe-area insets (status bar,
 * Android navigation bar, home indicator).
 */
export function useVisualViewportKeyboard(
  overlayRef?: RefObject<HTMLElement | null>,
): VisualViewportKeyboard | null {
  const [keyboard, setKeyboard] = useState<VisualViewportKeyboard | null>(null);

  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;

    let baseline: ViewportBaseline | null = null;

    const update = () => {
      const focused = isKeyboardTarget(document.activeElement);
      if (!focused || !baseline) {
        setKeyboard(null);
        return;
      }

      const layoutHeight = document.documentElement.clientHeight;
      const shrunk =
        baseline.visualHeight - vv.height >= KEYBOARD_MIN_PX ||
        baseline.layoutHeight - layoutHeight >= KEYBOARD_MIN_PX;
      const zoomed = Math.abs(vv.scale - 1) > 0.01;
      let next: VisualViewportKeyboard | null = null;
      if (!zoomed && shrunk) {
        const box = overlayRef?.current?.offsetParent?.getBoundingClientRect() ?? {
          top: 0,
          bottom: layoutHeight,
        };
        const visibleTop = Math.max(vv.offsetTop, box.top);
        const visibleBottom = Math.min(vv.offsetTop + vv.height, box.bottom);
        next = {
          occludedBottom: Math.max(0, Math.round(box.bottom - visibleBottom)),
          viewportHeight: Math.max(0, Math.round(visibleBottom - visibleTop)),
        };
      }
      setKeyboard((prev) =>
        prev?.occludedBottom === next?.occludedBottom &&
        prev?.viewportHeight === next?.viewportHeight
          ? prev
          : next,
      );
    };

    const captureBaseline = () => {
      baseline = {
        visualHeight: vv.height,
        layoutHeight: document.documentElement.clientHeight,
      };
    };

    const onFocusIn = (event: FocusEvent) => {
      if (!isKeyboardTarget(event.target)) return;
      // Moving between two editables keeps the keyboard up, so a shrunken
      // baseline is kept until the viewport has recovered. Re-capturing it
      // here would make the keyboard's own height the new "normal" and hide
      // the keyboard for the rest of the session (no shrink is left to see).
      if (!baseline || vv.height >= baseline.visualHeight) captureBaseline();
      update();
    };
    const onFocusOut = () => {
      // The baseline is not dropped here: a blur can be one half of a
      // focus change between two editables, and the recovery check on the
      // next focusin covers a keyboard that really closed in between.
      update();
    };
    const onOrientationChange = () => {
      // Rotating changes both heights; with an editable still focused, the
      // post-rotation geometry becomes the new normal.
      baseline = null;
      if (isKeyboardTarget(document.activeElement)) captureBaseline();
      update();
    };

    update();
    vv.addEventListener("resize", update);
    vv.addEventListener("scroll", update);
    window.addEventListener("resize", update);
    window.addEventListener("orientationchange", onOrientationChange);
    document.addEventListener("focusin", onFocusIn);
    document.addEventListener("focusout", onFocusOut);
    return () => {
      vv.removeEventListener("resize", update);
      vv.removeEventListener("scroll", update);
      window.removeEventListener("resize", update);
      window.removeEventListener("orientationchange", onOrientationChange);
      document.removeEventListener("focusin", onFocusIn);
      document.removeEventListener("focusout", onFocusOut);
    };
  }, [overlayRef]);

  return keyboard;
}
