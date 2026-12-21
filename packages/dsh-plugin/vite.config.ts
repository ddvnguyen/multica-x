import { fileURLToPath } from "node:url";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { islandPropertyRules } from "./scripts/island-property-rules.mjs";
import { islandFontFaceRules } from "./scripts/copy-fonts.mjs";
import { collect } from "../../scripts/mmx-version.mjs";

/**
 * The build stamp (M-155, M-655): `<upstream>-<sha9>-<yyMMMDD>-<HHMM>`, one
 * string per build.
 *
 * CI passes `MMX_BUILD_JSON` — the payload `scripts/mmx-version.mjs --from-git`
 * printed for the exact commit it asserts — so one SHA always builds one string
 * no matter how fresh the turbo cache is. A local build stamps its own wall
 * clock, which is what "build time" means off CI.
 */
const mmxBuild = process.env.MMX_BUILD_JSON
  ? JSON.parse(process.env.MMX_BUILD_JSON)
  : collect();

/**
 * The island bundle.
 *
 * dsh fetches a plugin's client artifact as a classic script and takes the
 * module table it registers, so the output is one CommonJS body that
 * `scripts/wrap-client.mjs` wraps in `window.__ModuleLoader__.load({ id, factory })`.
 *
 * Everything is bundled except React: since DSH 0.3.0 the shell ships
 * React 19, so `react`, `react-dom`, `react-dom/client` and
 * `react/jsx-runtime` are externalized onto the shell's module table and one
 * React instance is shared between shell and island. The wrapper still asks
 * for the shell's `createElement` for *element creation* on the shell side
 * of the seat.
 */
export default defineConfig({
  plugins: [react(), tailwindcss(), islandPropertyRules()],
  // The island keeps its own Light/Dark setting (see src/client/theme-mode.ts).
  resolve: { alias: [{ find: /^next-themes$/, replacement: fileURLToPath(new URL("./src/client/theme-mode.ts", import.meta.url)) }] },
  define: {
    "process.env.NODE_ENV": JSON.stringify("production"),
    "import.meta.env.MODE": JSON.stringify("production"),
    // The injected build identity (M-155); replaced in every bundled module,
    // including @multica/views' compiled output, which probes it with typeof.
    __MMX_BUILD__: JSON.stringify(mmxBuild),
    // The island's bundled @font-face rules (M-1035), read from the workspace's
    // fontsource sheets at build time so the client needs no font imports.
    __MMX_FONT_FACES__: JSON.stringify(islandFontFaceRules()),
  },
  build: {
    outDir: "lib",
    // tsc has already written the host half here.
    emptyOutDir: false,
    cssCodeSplit: false,
    sourcemap: false,
    target: "es2022",
    lib: {
      entry: "src/client/index.ts",
      formats: ["cjs"],
      fileName: () => "client.bundle.cjs",
    },
    rollupOptions: {
      external: ["react", "react-dom", "react-dom/client", "react/jsx-runtime"],
      output: {
        assetFileNames: "client.bundle[extname]",
        inlineDynamicImports: true,
      },
    },
  },
});
