import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import BalancedSequencer from "./test/balanced-sequencer";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./test/setup.ts"],
    include: ["**/*.test.{ts,tsx}"],
    // Slow self-hosted runners (server-01, 15W APU) exceed the 5s default
    // under concurrent shards; 15s keeps real hangs detectable.
    testTimeout: 15000,
    sequence: { sequencer: BalancedSequencer },
  },
});
