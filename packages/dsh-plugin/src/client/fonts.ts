import { installFontFaceRules } from "./property-shim";

/**
 * The island's typography faces (M-1035).
 *
 * The shell document does not load the fork's fonts and a shadow tree ignores
 * `@font-face` rules declared inside it, so the island carries the same
 * variable faces the desktop app loads (Inter with its optical-size axis and
 * true italic, Geist Mono for code) and registers their @font-face rules on the
 * document, once, beside the Tailwind `@property` rules (`property-shim.ts`).
 *
 * The rules are injected at build time (`__MMX_FONT_FACES__` in vite.config.ts
 * and vitest.config.ts) from the workspace's fontsource sheets, with their
 * `./files/...` URLs rewritten to the host's `/multica/assets/` route. The
 * woff2 files are copied into `lib/assets` by `scripts/copy-fonts.mjs`, which
 * keeps the client bundle small while the browser fetches only the unicode-range
 * files the visible text needs. Reading the workspace's hoisted fontsource
 * packages at build time rather than adding dsh-plugin dependencies keeps the
 * upstream `pnpm-lock.yaml` flat under the fork diff ratchet.
 */

/** Same-origin path prefix the host half serves the font files under. */
export const ISLAND_FONT_ASSET_PREFIX = "/multica/assets/";

declare const __MMX_FONT_FACES__: string;

/** The three fontsource sheets, rewritten for the host route and concatenated. */
export const ISLAND_FONT_FACE_RULES = __MMX_FONT_FACES__;

/** Register the island's @font-face rules on a document, once. */
export function installIslandFonts(doc: Document): boolean {
  return installFontFaceRules(doc, ISLAND_FONT_FACE_RULES);
}
