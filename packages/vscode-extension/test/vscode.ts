/**
 * The editor API stub Vitest resolves `vscode` to. Host unit tests exercise
 * pure helpers only; nothing here talks to a running editor.
 */
export const workspace = {
  getConfiguration: () => ({
    get: (_key: string, fallback?: unknown) => fallback,
    inspect: () => undefined,
  }),
};

export const window = {};
export const Uri = {};
export const env = {};
