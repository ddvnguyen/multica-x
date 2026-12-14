# freebuff-vscode

VS Code (code-server) extension that shows the Freebuff web UI in one editor
tab, with the app's left menu moved to the VS Code side bar (the side bar copy
shows the menu; the tab collapses its own menu and hides the duplicate icon
rail). A runtime selector lives in the Freebuff activity-bar view.

Closing the tab tears down its streams and sockets. A write the page already
posted (a string-body POST such as the exit engagement) is not aborted and
finishes on the host. VS Code drops messages a page posts from `pagehide`
once the panel is disposed, so the page's own exit engagement is not
delivered on tab close; the bridge never synthesizes or replays it.

Each page is bound to the runtime it was built from. After a runtime switch,
a late write from the previous page still goes to the previous runtime; it
cannot open a stream or socket there, and nothing from it reaches the new
runtime. A webview the host did not build has no runtime and its messages
are refused.

The package ships no Freebuff code: on first use it mirrors the UI files out
of the selected runtime (assets, fonts, wallpapers, on-demand chunks) and
bridges `fetch` / `EventSource` / `WebSocket` through the extension host to
that runtime only. Ad calls and ad images pass through untouched, exactly as
in a browser.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `freebuff.runtimeUrl` | `http://127.0.0.1:4320` | Primary runtime (loopback). Switching reloads the tab. |
| `freebuff.extraRuntimeUrls` | `[]` | Extra runtime base URLs probed for the selector. Point this at a stub runtime for tests. |
| `freebuff.enginePortRange` | `"4330-4339"` | Loopback port range probed for multi-engine runtimes (at most 100 ports). |
| `freebuff.cacheDir` | `""` | UI mirror directory. Empty means VS Code global storage. Set it to a workspace-disk path (for example `/mnt/workspace/cache/freebuff-ui`) so tests and throwaway servers do not fill the home disk. |

The selector lists only runtimes whose `/__freebuff/health` answers, primary
first, and refreshes every 15 s while the side-bar view is visible. A version
that is not `0.0.188` shows an "unsupported version" message instead of the UI.

## Test

```sh
pnpm --filter freebuff-vscode test
```

`test/lib.test.js` covers the pure helpers (bridge URL guard including the
webview-host `/api/` mapping, wallpaper thumbs, engine range, cache dir,
sidebar escaping, external-URL gate). `test/bridge.test.js` executes the
injected page bridge in a `vm` context (terminal socket mapping,
`WebSocket.OPEN`, FormData upload with multipart boundary, streaming
`Response` with `body`/`clone`, React `setAttribute` images, unique page ids,
string-body POSTs going out before `fetch` returns) and the host handlers
against loopback stub servers (streamed chunks in order, upload bytes intact,
ws text frames as text, connection cleanup on switch). `test/panel.test.js`
drives the editor tab against a `vscode` stub whose `panel.webview` throws
after dispose: closing the tab cleans up, reopening builds a fresh page, a
POST already on its way still reaches the runtime, and only response streams
are aborted. No browser, no `:4320` writes, no ad calls.

## Install / uninstall (throwaway code-server, 127.0.0.1 only)

```sh
pnpm --filter freebuff-vscode run build
pnpm --filter freebuff-vscode exec vsce package --no-dependencies
code-server --auth none --disable-telemetry \
  --user-data-dir /mnt/workspace/tmp/fb-test/user \
  --extensions-dir /mnt/workspace/tmp/fb-test/ext \
  --socket-path /mnt/workspace/tmp/fb-test/code.sock &
code-server --install-extension freebuff-vscode-0.0.3.vsix \
  --extensions-dir /mnt/workspace/tmp/fb-test/ext
# uninstall:
code-server --uninstall-extension multica.freebuff-vscode \
  --extensions-dir /mnt/workspace/tmp/fb-test/ext
# stop the server by its exact PID, then delete /mnt/workspace/tmp/fb-test
```

Set `freebuff.cacheDir` to a directory under `/mnt/workspace` before opening
the tab. Never install into the live code-server.
