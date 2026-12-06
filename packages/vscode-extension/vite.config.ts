import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

const here = dirname(fileURLToPath(import.meta.url));

/**
 * The build's identity for the About row (M-743 slice 4): the full MMX tag
 * `<upstream>-<sha9>-<yyMMMDD>-<HHMM>`, stamped by package.sh from
 * `scripts/mmx-version.mjs --json` into `MMX_DEFINE`, so the VSIX version
 * (which omits the SHA — month names do not sort as semver prerelease text)
 * stays traceable to its commit. A plain `vite build` stamps nothing and the
 * row hides, the same rule as the dashboard's `mmxBuild()`.
 */
function mmxBuildDefine(): string {
  // package.sh passes the mmx-version payload through the environment; a
  // committed manifest is never needed.
  if (process.env.MMX_DEFINE !== undefined) return process.env.MMX_DEFINE;
  try {
    // A stamped dist (packaged, then unpacked for inspection) still knows
    // itself: the manifest package.sh wrote beside the bundle.
    const manifest = readFileSync(resolve(here, "dist/webview/manifest.json"), "utf8");
    const build = JSON.parse(manifest);
    if (typeof build?.stamp === "string" && typeof build?.sha === "string") {
      return JSON.stringify({
        version: build.version,
        stamp: build.stamp,
        utc: build.utc,
        sha: build.sha,
      });
    }
  } catch {
    // Unstamped local build: About shows nothing, truthfully.
  }
  return "null";
}

/**
 * The webview bundles: one per surface (panel tabs, side bar).
 *
 * `base: "./"` keeps every emitted asset reference relative: the host rewrites
 * them to `webview.asWebviewUri` URLs, and an absolute `/assets/...` would
 * resolve against the editor origin instead of the extension's own folder.
 * Entries share chunks (React is not bundled twice), and every chunk loads
 * through a static `<script type="module">` tag the host stamps with the CSP
 * nonce — no dynamic `import()` appears in either entry, so no script tag is
 * ever injected without one.
 */
export default defineConfig({
  define: {
    __MMX_BUILD__: mmxBuildDefine(),
  },
  root: "src/webview",
  base: "./",
  plugins: [react(), tailwindcss()],
  build: {
    outDir: "../../dist/webview",
    emptyOutDir: true,
    cssCodeSplit: false,
    sourcemap: false,
    target: "es2022",
    // No modulepreload hints: the host stamps nonces on script tags, not
    // on injected preload links.
    modulePreload: false,
    rollupOptions: {
      input: {
        index: "src/webview/index.html",
        sidebar: "src/webview/sidebar.html",
      },
      output: {
        inlineDynamicImports: false,
        manualChunks: undefined,
        entryFileNames: "assets/[name].js",
        chunkFileNames: "assets/[name].js",
        assetFileNames: "assets/[name][extname]",
      },
    },
  },
});
