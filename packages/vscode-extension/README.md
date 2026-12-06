# Multica for VS Code

The Multica board and issue detail inside VS Code, as **editor tabs and split
panels**. Each panel is a webview that renders the same `@multica/views`
components the web and desktop apps render; a thin extension host holds the
token and relays HTTP and WebSocket traffic.

This is the M-719 proof of concept: slice 1 of the architect's plan, with the
packaging the Owner asked for — one panel per resource rather than a single SPA
in one webview.

## What works

- **Board** (`Multica: Open Board`) and **issue detail** (`Multica: Open Issue…`),
  each in its own tab, with `retainContextWhenHidden` keeping a background
  panel's queries and filters alive.
- Clicking an issue on the board opens (or focuses) that issue's tab.
- Kanban drag-and-drop, comments, realtime updates, inline attachment images
  and uploads all run through the bridge.
- The token lives in `SecretStorage` (or, for a systemd-managed IDE, a 0600
  `EnvironmentFile`); it never enters a webview document, and the panel's CSP
  blocks every network origin except its own assets.

## Configuration

| Setting | Meaning |
| --- | --- |
| `multica.serverUrl` | Multica base URL, e.g. `http://192.168.7.99:3702` (application scope: user setting only) |
| `multica.workspaceSlug` | Workspace to open; empty uses the first one the token can read (workspace override allowed) |
| `multica.updateCommand` | Command run by `Multica: Update VS Code Server` (application scope: user setting only) |

`multica.serverUrl` and `multica.updateCommand` are read from the user (global)
value only, and their `application` scope makes VS Code reject a workspace or
folder value outright. A folder's `.vscode/settings.json` cannot redirect the
token or pick the shell command the update action runs, even in Restricted
Mode. `machine` scope would express the same intent, but code-server's remote
extension host loses machine-scoped values when the workbench rewrites
`settings.json` (changing the colour theme is enough) and the panel then cannot
resolve its server; `application` survives that rewrite.

Sign in with `Multica: Sign In` (personal access token) or set
`MULTICA_VSCODE_TOKEN` in the environment the IDE server runs under.

## Build

```bash
pnpm -C packages/vscode-extension build     # dist/host + dist/webview
pnpm -C packages/vscode-extension typecheck
pnpm -C packages/vscode-extension test
```

`dist/host` is the extension host (CommonJS), `dist/webview` the Vite bundle the
panels load. The build does **not** produce a VSIX; stamp and package one with
`package.sh` (M-743 slice 4) — nothing is committed to `package.json`:

```bash
cd packages/vscode-extension
./scripts/package.sh --vsix <mmx-json>   # full MMX tag into dist/webview/manifest.json
# prints e.g. multica-vscode-0.14.1-26DEC06-1459.vsix; package.json stays 0.1.0
```

The VSIX version omits the short SHA (month names do not sort as semver
prerelease text), so install and rollback always use `--force`:

```bash
./scripts/install-vsix.sh multica-vscode-0.14.1-26DEC06-1459.vsix --restart
./scripts/install-vsix.sh --rollback --restart   # previous file in vsix-history
```

`Multica: About Multica` shows the installed version; the matching commit is
in the Output log and in Settings → Account. Keyboard shortcuts (all
`ctrl+alt` / `cmd+alt`, editor-safe): Board `B`, Inbox `E`, My issues `M`,
Search `F`, New issue `C`, Open issue `I`. Narrow splits (< 600px) render the
fork's compact density; Settings → Appearance still rules afterwards.

See `deploy/vscode-ide/` for the code-server unit, the gateway, the updater and
the install steps this POC was verified against.

## Not in this slice

Team management, skills, MOCT memory, the Activity Bar tree and the "open issue
to the side" command are slice 2/3 in the architecture document. The transport,
storage and navigation seams they need are already in place.
