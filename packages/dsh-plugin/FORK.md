# Fork provenance

This package renders six Multica views — issues, agents, skills, inbox, chat and
settings — inside DeepSeek Harness. What it renders is not a re-implementation: it is this
repository, which is a fork of Multica. This file records which fork, what it may
consume, and how it is expected to diverge.

## Bases

| | |
| --- | --- |
| Upstream | `multica-ai/multica` at `v0.17.4` (`62f74502cde24882c5cced6ee8d96310112c1274`) |
| Fork base | `996ac633a` |
| Fork of record | this repository, target branch `multica-moct` |
| Island UI baseline | upstream `v0.15.0` rail/panel/theme/header surface (M-846 Slice A) |

Both bases are recorded so a reader can tell the upstream release line from the
fork commit whose plugin rendering was last checked. A fork update that moves
the second number is a plugin change, and the island's tests are expected to be
re-run with it. The island UI baseline is the upstream release whose rail icon
set, Work/Team side-bar panels, theme wiring and tab header the island mounts
verbatim (M-846 Slice A): the rail glyph geometry was verified byte-identical
to that release's `packages/ui/icons/glyphs.ts`, and the panels are the
release's own `SpacePanelContent` (Work `WorkPanel`, Team `TeamPanel`), reached
through `src/fork.ts` like every other fork surface.

## What the plugin may consume

One module — [`src/fork.ts`](src/fork.ts) — and one stylesheet —
[`src/client/island.css`](src/client/island.css). Nothing else under
`packages/dsh-plugin/src` may name an `@multica/*` module, and no source file may
reach outside the package with a relative path.

`scripts/check-fork-entry.mjs` enforces both, and it also requires each specifier
used by those two files to be a **published export** of its package (present in
that package's `package.json` `exports`). `pnpm lint` runs it, so a deep import
fails the build rather than landing in a review.

Two consequences are deliberate:

- The plugin depends on the fork's public surface, not on whatever a file happens
  to export. A fork refactor cannot silently change what the island imports.
- The island's surface is enumerable. `src/fork.ts` is the complete list of fork
  behaviour this panel depends on, and it is meant to stay short.

## Divergence policy

The fork is allowed to diverge from upstream — that is why it exists. This plugin
is not. Rules, in order:

1. **Hide, do not delete.** Surfaces the panel must not show (GitHub/Slack
   integrations, billing, autopilots, squads) are hidden in the island, not
   removed from the fork. A hidden surface stays reachable from the web app.
2. **Prefer fork changes over plugin workarounds.** If the island needs a
   capability, add it to the fork behind a normal public export and import it in
   `src/fork.ts`. Do not fork behaviour by CSS overrides or DOM surgery — those
   are invisible to the gate and break on the next fork update.
3. **Transport stays on the host.** The island talks to `/multica/*` on the dsh
   origin and nothing else. No Multica URL or token ever reaches the browser, and
   no request is CORS-shaped. A future fork change that requires the browser to
   know a Multica origin is an architectural change, not a plugin tweak.
4. **React 19 is shared; the shadow root stays.** Since DSH 0.3.0 the shell
   ships React 19, so the island externalizes `react`/`react-dom` onto the
   shell's module table (`vite.config.ts`) and one React instance serves both.
   The shadow root is kept for style isolation, not React isolation — dropping
   it needs build-time scoping of the whole sheet plus a computed-style test.
   The fork must never be downgraded to match an older shell: on a pre-0.3.0
   (React 18) shell this plugin does not activate. The shell-rendered seam
   components (`seat.ts`, the rail badges) stay hook-free regardless.
5. **Record the base.** When the fork's rendering surface moves, update the fork
   base above in the same change that adapts the island.

## Updating the fork base

1. Move the fork base to the new commit and read the diff for anything in
   `packages/core`, `packages/ui` or `packages/views` that the exports in
   `src/fork.ts` depend on.
2. `pnpm --filter @multica/dsh-plugin test` — the island tests render each of the
   six views (board, agents, skills, inbox, chat, settings) against a stubbed
   backend, so a changed provider or route contract shows up there rather than
   in a browser.
3. `pnpm lint` in the package for the gate, then the workspace `pnpm -w build`.
