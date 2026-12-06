import { readdir, readFile } from "node:fs/promises";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

/**
 * Fail the build unless the fork is reached through `src/fork.ts` alone.
 *
 * Why a gate and not just a review: the panels are a fork consumer like the web
 * and desktop apps. When one file can import any internal path, a refactor of
 * the fork silently reaches the extension and the extension stops being a
 * consumer of the published surface.
 */
const packageRoot = resolve(dirname(fileURLToPath(import.meta.url)), "..");
// M-761: the gateway is three modules — `fork-core` (shell every entry
// needs), `fork-pages` (React.lazy pages) and `fork-locales` (active
// language). Nothing else under `src` may reach `@multica/*` directly.
const FORK_ENTRIES = new Set(["src/fork.ts", "src/fork-core.ts", "src/fork-pages.ts", "src/fork-locales.ts"]);
const FORK_ENTRY = "src/fork.ts";
const IMPORT = /(?:from\s+|import\s*\(\s*|import\s+)["'](@multica\/[^"']+)["']/g;

const files = await collect(join(packageRoot, "src"));
const violations = [];
const specifiers = new Set();

for (const file of files) {
  const relative = file.slice(packageRoot.length + 1).split("\\").join("/");
  const source = await readFile(file, "utf8");
  for (const match of source.matchAll(IMPORT)) {
    if (FORK_ENTRIES.has(relative)) {
      specifiers.add(match[1]);
      continue;
    }
    violations.push(`${relative}: imports ${match[1]}`);
  }
}

if (violations.length > 0) {
  console.error("vscode-extension provenance gate failed:");
  for (const violation of violations) console.error(`  - ${violation}`);
  console.error(`\nThe fork may only be reached through ${[...FORK_ENTRIES].join(", ")}.`);
  process.exit(1);
}

console.log(
  `vscode-extension provenance gate: ${files.length} files checked, fork reached only through fork-*.ts (${specifiers.size} specifiers)`,
);

async function collect(directory) {
  const entries = await readdir(directory, { withFileTypes: true });
  const found = [];
  for (const entry of entries) {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) {
      found.push(...(await collect(path)));
    } else if (/\.(ts|tsx)$/.test(entry.name)) {
      found.push(path);
    }
  }
  return found;
}
