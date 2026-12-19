import { copyFile, mkdir } from "node:fs/promises";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { basename, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

/**
 * Build-time copy of the font files `src/client/fonts.ts` serves.
 *
 * The client gets the @font-face rules through `__MMX_FONT_FACES__` (built by
 * `islandFontFaceRules()` here and injected by vite/vitest config), while the
 * woff2 files stay static assets served from `/multica/assets/`. This script
 * reads the same three sheets and copies exactly the files they reference, so
 * a fontsource upgrade cannot leave a dangling URL or ship unused subsets.
 *
 * The fontsource packages are already part of the workspace (the desktop app
 * loads them) and the repo hoists dependencies, so the sheets resolve through
 * the workspace root instead of adding entries to pnpm-lock.yaml (upstream
 * file, kept flat by the fork diff ratchet).
 */
const packageRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const resolveFromPackage = createRequire(join(packageRoot, "package.json"));

const SHEETS = [
  { pkg: "@fontsource-variable/inter", css: "opsz.css" },
  { pkg: "@fontsource-variable/inter", css: "opsz-italic.css" },
  { pkg: "@fontsource-variable/geist-mono", css: "index.css" },
];

const URL_PATTERN = /url\(\s*(['"]?)\.\/files\/([^)'"]+)\1\s*\)/g;

function sheetPath(pkg, css) {
  return resolveFromPackage.resolve(`${pkg}/${css}`);
}

/** The three @font-face sheets with their file URLs on the host's route. */
export function islandFontFaceRules(sheets = SHEETS) {
  return sheets
    .map(({ pkg, css }) =>
      readFileSync(sheetPath(pkg, css), "utf8").replace(
        URL_PATTERN,
        (_match, _quote, file) => `url("/multica/assets/${file}")`,
      ),
    )
    .join("\n");
}

export function fontFilesFor(sheets = SHEETS) {
  const files = new Set();
  for (const { pkg, css } of sheets) {
    const path = sheetPath(pkg, css);
    const text = readFileSync(path, "utf8");
    for (const match of text.matchAll(URL_PATTERN)) {
      if (match[2] !== undefined) files.add(join(dirname(path), "files", match[2]));
    }
  }
  return [...files].sort();
}

async function main() {
  const assetsDir = join(packageRoot, "lib", "assets");
  await mkdir(assetsDir, { recursive: true });
  const files = fontFilesFor();
  for (const file of files) {
    await copyFile(file, join(assetsDir, basename(file)));
  }
  console.log(`dsh-plugin fonts: ${files.length} woff2 files copied to lib/assets`);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  void main();
}
