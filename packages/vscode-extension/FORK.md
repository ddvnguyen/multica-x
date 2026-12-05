# Fork provenance

This package renders `@multica/views`, `@multica/core` and `@multica/ui` inside
VS Code webview panels. It is a **consumer** of that surface, exactly like
`apps/web` and `apps/desktop`.

`src/fork.ts` is the only module that may name an `@multica/*` specifier.
`scripts/check-fork-entry.mjs` fails `pnpm lint` otherwise, and
`eslint.config.mjs` reports the same rule in the editor.

When a panel needs another capability, add it to `src/fork.ts` — never at the
call site — and only when it is a public package export. Keep the list short:
every entry is surface the extension must keep working across fork updates.
