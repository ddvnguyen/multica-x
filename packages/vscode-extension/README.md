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
| `multica.serverUrl` | Multica base URL, e.g. `http://192.168.7.99:3702` |
| `multica.workspaceSlug` | Workspace to open; empty uses the first one the token can read |
| `multica.updateCommand` | Command run by `Multica: Update VS Code Server` |

Sign in with `Multica: Sign In` (personal access token) or set
`MULTICA_VSCODE_TOKEN` in the environment the IDE server runs under.

## Build

```bash
pnpm -C packages/vscode-extension build     # dist/host + dist/webview
pnpm -C packages/vscode-extension typecheck
pnpm -C packages/vscode-extension test
```

`dist/host` is the extension host (CommonJS), `dist/webview` the Vite bundle the
panels load. See `deploy/vscode-ide/` for the code-server unit, the updater and
the portal wiring this POC was verified against.

## Not in this slice

Team management, skills, MOCT memory, the Activity Bar tree and the "open issue
to the side" command are slice 2/3 in the architecture document. The transport,
storage and navigation seams they need are already in place.
