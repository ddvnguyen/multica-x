# dsh plugin

Verified against `multica-moct` at `996ac633a` plus the M-964 S4-Build
externalization branch (shared React 19 on DSH 0.3.0).

`packages/dsh-plugin` has a host and a browser client. Its seven rail entries
open issues, agents, skills, inbox, decisions, chat and settings
(`packages/dsh-plugin/src/client/index.ts:61-105`); they register in
`sidebar.panellist` and `main` (`packages/dsh-plugin/src/client/index.ts:257-272`).
The island attaches a shadow root and creates a React root
(`packages/dsh-plugin/src/client/island.ts:82,139`). On DSH 0.3.0+ the island
shares the shell's React 19 — `react`, `react-dom`, `react-dom/client` and
`react/jsx-runtime` are externalized in `packages/dsh-plugin/vite.config.ts` —
while the shadow root is kept for style isolation. Pre-0.3.0 (React 18) shells
are unsupported. The boundary is recorded in
`packages/dsh-plugin/FORK.md` (divergence rule 4). One 0.3.0 slot change
matters: `sidebar.toggle.badge` became a single slot, so the owner-presence
badge registers at priority -1 and shadows the shell's desktop-update badge
(`packages/dsh-plugin/src/client/owner-presence-badge.ts`).

```mermaid
flowchart LR
  R["dsh rail rows"] --> I["React island in shadow root"]
  I -->|"same-origin /multica"| P["host proxy"]
  P --> BE["multica-be"]
```

The host proxy defines `/multica` and `/multica/ws` and reads server URL and
token fallbacks from the host environment (`packages/dsh-plugin/src/proxy.ts:31-33,90-94`).
GitHub/Slack integrations, billing, autopilots and squads are hidden panel
areas (`packages/dsh-plugin/src/client/navigation.ts:21-27`); the fork policy
is hide rather than delete (`packages/dsh-plugin/FORK.md:40-47`).

All `@multica/*` imports enter through `src/fork.ts` and the island stylesheet;
`FORK.md` describes the public-export gate (`packages/dsh-plugin/FORK.md:21-31`).
The package lint script runs the gate (`packages/dsh-plugin/package.json:44`).
The same policy records the base and requires the island to be adapted and
tested when its rendering base moves (`packages/dsh-plugin/FORK.md:59-70`).

For build, test, lint and typecheck commands use the scripts in
`packages/dsh-plugin/package.json:40-46`, for example:

```sh
pnpm --filter @multica/dsh-plugin test
```

The header project picker is gone (M-1165): project filtering lives in the issue views, and a project row in the Work panel opens that project's issues.

## Unverified

- Live shell behavior was verified on lane z running DSH 0.3.0-rc.4 /`node`
  v24.24.0 (2026-12-18, M-964): the island board renders light and dark.
  Production/dsh-x still run the older host until the Owner-gated cutover.
- The dsh host's own slot implementation is in a separate repository.
