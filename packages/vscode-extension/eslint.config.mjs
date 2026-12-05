import reactConfig from "@multica/eslint-config/react";

/**
 * The fast mirror of the provenance gate (`scripts/check-fork-entry.mjs`).
 *
 * Only `src/fork.ts` may name the fork; every other file imports `../fork`. The
 * editor gets the error immediately, and the script is the gate that runs in CI.
 */
export default [
  ...reactConfig,
  {
    ignores: ["dist/", "node_modules/"],
  },
  {
    files: ["src/**/*.{ts,tsx}"],
    ignores: ["src/fork.ts"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          patterns: [
            {
              group: ["@multica/*", "@multica/**"],
              message:
                "Import the fork through ./fork (or ../fork). The provenance gate rejects any other @multica/* specifier.",
            },
          ],
        },
      ],
    },
  },
  {
    // The fork and React are bundled into the webview artifact, so they are
    // build-time dependencies of the app half. `ws` stays a real dependency:
    // the extension host imports it at runtime.
    files: ["src/fork.ts", "src/webview/**/*.{ts,tsx}"],
    rules: {
      "import-x/no-extraneous-dependencies": [
        "error",
        { devDependencies: true, peerDependencies: true },
      ],
    },
  },
  {
    // The provenance gate and the build config are Node scripts.
    files: ["scripts/**/*.mjs", "vite.config.ts"],
    languageOptions: {
      globals: { console: "readonly", process: "readonly" },
    },
  },
];
