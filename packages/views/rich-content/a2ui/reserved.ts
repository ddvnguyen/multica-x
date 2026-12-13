/**
 * Reserved height for A2UI blocks (M-883, Slice 2).
 *
 * Mirrors the `html-block-preview.tsx` sessionStorage-cache pattern: the
 * lazy shell reserves a stable height before mount so virtualized lists do
 * not shift when a near-viewport surface builds. A2UI surfaces are static
 * DOM (no async diagram render, no iframe bridge), so the default is a
 * modest card-sized reservation.
 *
 * NOT safe to call during render (reads sessionStorage); call it from an
 * effect-gated hook like `useReservedHeightPx` in `rich-code-block.tsx`.
 */

import { hashSource } from "../../editor/utils/source-hash";

const HEIGHT_CACHE_PREFIX = "multica:a2ui-block:height:";

/** Reserved height before any render. */
export const A2UI_BLOCK_DEFAULT_RESERVED_PX = 220;

function readCachedHeight(body: string): number | null {
  if (typeof window === "undefined") return null;
  try {
    const raw = window.sessionStorage.getItem(
      HEIGHT_CACHE_PREFIX + hashSource(body),
    );
    const height = raw == null ? Number.NaN : Number(raw);
    return Number.isFinite(height) && height > 0 ? height : null;
  } catch {
    return null;
  }
}

export function reservedA2uiBlockHeightPx(body: string): number {
  return readCachedHeight(body) ?? A2UI_BLOCK_DEFAULT_RESERVED_PX;
}
