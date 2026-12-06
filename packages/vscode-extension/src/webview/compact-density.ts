import { useAppearanceStore } from "../fork-core";

/**
 * Compact density for narrow splits, once per document (M-743 slice 4).
 *
 * A webview document keeps one width band for its life: a side-bar document
 * is narrow, a tab document is wide. On first paint, a narrow document whose
 * stored density is still `default` switches to `compact` — the fork's
 * compact rows, group headers and nav items. After that the user's choice in
 * Settings → Appearance rules: the function never runs again in this
 * document, so an explicit `comfortable` (or a switch back to `default`) is
 * never clobbered by a resize or a remount.
 *
 * Idempotent and safe to call from every entry: the second call in the same
 * document is a no-op.
 */
let applied = false;

export function applyCompactDensityOnce(): void {
  if (applied) return;
  applied = true;
  try {
    if (!window.matchMedia("(max-width: 599px)").matches) return;
    const store = useAppearanceStore.getState();
    if (store.density === "default") store.set({ density: "compact" });
  } catch {
    // No matchMedia (tests) or a store without set: leave the default.
  }
}

/** Test seam: let the next `applyCompactDensityOnce` run again. */
export function resetCompactDensityOnce(): void {
  applied = false;
}
