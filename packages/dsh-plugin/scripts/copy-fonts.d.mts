/** Types for `copy-fonts.mjs`, which the Vite configs load at startup. */

export interface FontSheet {
  pkg: string;
  css: string;
}

export declare function islandFontFaceRules(sheets?: readonly FontSheet[]): string;
export declare function fontFilesFor(sheets?: readonly FontSheet[]): string[];
