import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

/**
 * The webview bundle.
 *
 * `base: "./"` keeps every emitted asset reference relative: the host rewrites
 * them to `webview.asWebviewUri` URLs, and an absolute `/assets/...` would
 * resolve against the editor origin instead of the extension's own folder.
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
    // One script, no chunks: the panel's CSP allows only nonce-carrying
    // scripts, and a lazily imported chunk is fetched by a script tag the
    // bundler injects without the nonce.
    modulePreload: false,
    rollupOptions: {
      output: {
        inlineDynamicImports: true,
        entryFileNames: "assets/[name].js",
        chunkFileNames: "assets/[name].js",
        assetFileNames: "assets/[name][extname]",
      },
    },
  },
});
