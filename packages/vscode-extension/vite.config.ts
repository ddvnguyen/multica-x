import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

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
