import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

// The webview's vite config is rooted at `src/webview`; the unit tests live
// beside the host and shared code, so they get their own root. `vscode` only
// exists inside a running editor, so the tests resolve it to a small stub.
export default defineConfig({
  resolve: {
    alias: {
      vscode: fileURLToPath(new URL("./test/vscode.ts", import.meta.url)),
    },
  },
  test: {
    include: ["src/**/*.test.ts"],
    environment: "node",
  },
});
