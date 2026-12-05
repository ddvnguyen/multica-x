import { defineConfig } from "vitest/config";

// The webview's vite config is rooted at `src/webview`; the unit tests live
// beside the host and shared code, so they get their own root.
export default defineConfig({
  test: {
    include: ["src/**/*.test.ts"],
    environment: "node",
  },
});
