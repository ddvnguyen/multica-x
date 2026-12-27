import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import BalancedSequencer from "./test/balanced-sequencer";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    pool: "vmThreads",
    vmMemoryLimit: "512MB",
    server: {
      deps: {
        inline: [/@a2ui\//, /@lit/, /^lit(\/|$)/],
      },
    },
    globals: true,
    setupFiles: ["./test/setup.ts"],
    include: ["**/*.test.{ts,tsx}"],
    sequence: { sequencer: BalancedSequencer },
  },
});
