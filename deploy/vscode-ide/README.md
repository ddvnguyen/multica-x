# VS Code service (M-719)

`code-server` as a **user** systemd unit on this host, bound to `127.0.0.1:8097`
and fronted by `code-server-proxy` on `127.0.0.1:8096` (the Antigravity HTML
shim, M-804; see below). That loopback origin is the only one that works out of
the box today, because a Multica panel is a VS Code **webview**, and webviews
need a trusted secure origin. Two things must be true at once:

1. **secure context** — webviews use `crypto.subtle`, which browsers remove from
   `http://<ip>` origins;
2. **trusted certificate** — the webview bootstrap is a service worker, and a
   service worker script cannot be registered behind a certificate the browser
   rejects.

`code-server-proxy` (M-804) is a dependency-free Node reverse proxy on `:8096`
in front of code-server on `:8097`. It passes everything through untouched
except Antigravity's hub document under `/proxy/<port>/`: there it rewrites
root-absolute asset tags and injects a small shim that prefixes same-host
absolute URLs (HTTP, WebSocket, EventSource, XHR, script/img/link setters) with
the `/proxy/<port>` prefix, and strips that prefix from `location` so the hub's
TanStack router still sees `/`. `agy --hub` assumes it is mounted at the root,
which code-server's path-based proxy is not. Restarting only the proxy keeps
editor sessions alive; restarting code-server restarts both (`PartOf`).

Measured on 2026-12-04 with a real Chromium against this unit:

| origin | workbench loads | Multica panel renders | why |
| --- | --- | --- | --- |
| `http://127.0.0.1:8096` | yes | **yes** | localhost is a secure context |
| `http://100.127.245.31:8096` (tailnet IP) | yes | no | `crypto.subtle` unavailable: code-server warns "insecure context — web views may not work" |
| `https://100.127.245.31:8096` (self-signed `cert: true`) | yes | no | service worker script fails cert validation |

So a tailnet-capable origin needs TLS that the *device* trusts. Two ways:

**Tailscale-terminated HTTPS (recommended).** One root-time step, then it can be
re-run unprivileged:

```bash
sudo tailscale set --operator="$USER"      # once per host
sudo tailscale serve --bg --https=8443 http://127.0.0.1:8096
# -> https://ddv-server-00.zubron-denebola.ts.net:8443/  (trusted cert)
```

Revert the unit to `--bind-addr 127.0.0.1:8096` (its committed value) and keep
`cert: false` when serving this way; `tailscale serve` owns the TLS.
**SSH port-forward (no root, works today).** From the other device:

```bash
ssh -N -L 8096:127.0.0.1:8096 ddv@100.127.245.31
# then open http://127.0.0.1:8096 on that device -- loopback, so webviews work
```

Both of those are **not live on this host yet**: `request_elevation` fails here
(`pkexec must be setuid root`), so the `tailscale serve` binding above has to be
run by a person. Until then the tailnet address stays closed.

**The public route works** (M-738, 2026-12-04): the Cloudflare tunnel reaches the
origin as `host.containers.internal:8096` = `10.88.0.1`, so
`code-server-gateway.service` forwards only that podman bridge address to
`127.0.0.1:8096` with socat. `code.ddvnguyen.com` stays behind Cloudflare Access;
the LAN, tailnet and virbr0 addresses are refused. Do not install the server
unit without the gateway: loopback alone would break the public URL.

**Why not the portal's `/p/8096/` path gateway** (tried 2026-12-04): code-server
must be proxied at the root. Its workbench resolves relative URLs against the
document and then navigates the document to `/`, so a path prefix escapes to the
portal root and every asset misses. Its own docs say the same: *"code-server
always listens at the root, you need a reverse proxy to rewrite the path."* A
portal tab for this service would need a dedicated hostname (Cloudflare ingress +
Access), not a gateway path. The portal entry added for that attempt was
reverted; `ports.yaml` is unchanged.

Why code-server and not another VS Code server:

| | code-server 4.146 | `code serve-web` 1.149 | openvscode-server 1.109.5 |
| --- | --- | --- | --- |
| Path-prefix hosting (portal `/p/<port>/`) | no: the workbench navigates the document to `/` | yes, with `--server-base-path` behind a prefix-preserving proxy | yes, with `--server-base-path` |
| Password auth built in | yes | connection token only | none |
| License | MIT | proprietary, single-user internal only | MIT |
| Marketplace | Open VSX | Microsoft (proprietary extensions) | Open VSX |
| Still released | yes | yes | no release since 2026-02 |

code-server loses the path-prefix row, which is why it is served from a root
origin rather than through the portal; the remaining rows are why it wins.

The extension's `engines.vscode` is `^1.100`, so code-server's Code 1.146 runs
it, and VSIX installs come from Open VSX or an unpacked directory.

## Layout

```
~/.local/lib/code-server-versions/<version>/   versioned installs
~/.local/lib/code-server-current ->            active version
~/.config/code-server/config.yaml              bind address + password (0600)
~/.config/code-server/multica.env              MULTICA_VSCODE_TOKEN (0600)
~/.config/systemd/user/code-server.service     the unit (this directory)
~/.config/systemd/user/code-server-gateway.service  tunnel forwarder (this directory)
~/.config/systemd/user/code-server-update.*     the daily updater (this directory)
~/.local/share/multica-ide/update.sh           the updater (this directory)
~/.local/share/code-server/extensions/         installed extensions
```

## Install

```bash
# 0. The server binary (versioned, behind a symlink).
TAG=$(curl -fsSL https://api.github.com/repos/coder/code-server/releases/latest \
  | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -1)
VER=${TAG#v}
mkdir -p ~/.local/lib/code-server-versions/$VER
curl -fsSL "https://github.com/coder/code-server/releases/download/$TAG/code-server-$VER-linux-amd64.tar.gz" \
  | tar -xz -C ~/.local/lib/code-server-versions/$VER --strip-components=1
ln -sfn ~/.local/lib/code-server-versions/$VER ~/.local/lib/code-server-current

# 1. The units and the updater.
install -Dm644 deploy/vscode-ide/code-server.service ~/.config/systemd/user/code-server.service
install -Dm644 deploy/vscode-ide/code-server-gateway.service ~/.config/systemd/user/code-server-gateway.service
install -Dm644 deploy/vscode-ide/code-server-update.service ~/.config/systemd/user/code-server-update.service
install -Dm644 deploy/vscode-ide/code-server-update.timer ~/.config/systemd/user/code-server-update.timer
install -Dm755 deploy/vscode-ide/update.sh ~/.local/share/multica-ide/update.sh

# 2. The token the panels authenticate with (never committed).
umask 077
printf 'MULTICA_VSCODE_TOKEN=%s\n' '<personal access token>' \
  > ~/.config/code-server/multica.env

# 3. Extensions directory points at the built package.
mkdir -p ~/.local/share/code-server/extensions
ln -sfn "$PWD/packages/vscode-extension" \
  ~/.local/share/code-server/extensions/multica.multica-vscode-0.1.0

# 4. Extension settings (server URL, workspace, update command).
mkdir -p ~/.local/share/code-server/User
cat > ~/.local/share/code-server/User/settings.json <<'JSON'
{
  "multica.serverUrl": "http://192.168.7.99:3702",
  "multica.workspaceSlug": "",
  "multica.updateCommand": "bash /home/ddv/.local/share/multica-ide/update.sh"
}
JSON

systemctl --user daemon-reload
systemctl --user enable --now code-server.service
systemctl --user enable --now code-server-proxy.service
systemctl --user enable --now code-server-gateway.service
systemctl --user enable --now code-server-update.timer
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8097/healthz
```

The gateway needs `socat` (`/usr/bin/socat`) on the host. It binds `10.88.0.1`,
which only exists while the `podman0` bridge is up; `StartLimitIntervalSec=0`
and `Restart=on-failure` keep it retrying through a boot race instead of
failing permanently.

## Extensions

`pnpm -C packages/vscode-extension build` only writes `dist/host` and
`dist/webview`; it does **not** produce a VSIX. Package one with `vsce` after
the build, or install straight from the directory:

```bash
pnpm -C packages/vscode-extension build

# Versioned VSIX (M-743 slice 4): stamped at package time, nothing committed
node scripts/mmx-version.mjs --commit "$SHA" --json > /tmp/mmx.json
(cd packages/vscode-extension && ./scripts/package.sh --vsix /tmp/mmx.json)
# e.g. packages/vscode-extension/multica-vscode-0.14.1-26DEC06-1459.vsix

# Install / rollback (always --force: month names do not sort as semver)
(cd packages/vscode-extension && \
  ./scripts/install-vsix.sh multica-vscode-0.14.1-26DEC06-1459.vsix --restart)
(cd packages/vscode-extension && ./scripts/install-vsix.sh --rollback --restart)

systemctl --user restart code-server.service
```

## Workspace trust

The workspace here is `$HOME`, and VS Code disables any extension whose install
location is inside an untrusted workspace folder: `_isDisabledByWorkspaceTrust()`
answers true before it looks at `capabilities.untrustedWorkspaces`. User
extensions live in `~/.local/share/code-server/extensions`, which is inside
`$HOME`, so on a fresh browser profile opened in Restricted Mode Multica's
commands stay hidden from the Command Palette.

Grant trust once for this folder: click **Trust** on the Restricted Mode banner,
or run **Workspaces: Manage Workspace Trust** from the Command Palette. The
decision is stored per browser profile, so a new profile asks again. Do not turn
workspace trust off globally (`--disable-workspace-trust`): that trusts every
folder and every extension on the editor, including a freshly cloned repository.

## Updates

From the editor: Command Palette → **Multica: Update VS Code Server**. It runs
`multica.updateCommand` detached, so the restart that follows does not kill the
command that asked for it.

From a shell: `bash ~/.local/share/multica-ide/update.sh`.

The unattended path is `code-server-update.timer`: `OnCalendar=daily` with a 2 h
`RandomizedDelaySec`, `Persistent=true`, running the oneshot
`code-server-update.service`. It is enabled the same way the server is
(`systemctl --user enable --now code-server-update.timer`).

Either way the previous version stays on disk; the script rolls back if the new
build does not answer `/healthz` within 30 seconds. `CODESERVER_TAG=v4.145.2`
pins a release instead of taking the latest, which is also how the rollback branch
is rehearsed.

Proven end to end on 2026-12-04 against the live unit:

```
latest, already installed  switching to 4.146.0 -> healthy (1 s)
pinned download            downloading 4.145.2 -> switching -> healthy (9 s, 699 MB)
broken build               switching to 0.0.0-broken -> did not become healthy in 30 s
                           -> rolling back to 4.145.2 -> healthz 200, exit 1
```

The timer itself shows up in `systemctl --user list-timers` with the next run
scheduled; its first fired run is the first line above's code path.

## Verified (2026-12-04, code-server 4.146.0 / Code 1.146.0)

Driven through a real Chromium against this unit on its loopback origin, and
re-checked after a service restart:

- board panel renders live workspace data;
- `Multica: Open Issue…` opens M-719 in its own tab (title and body correct);
- a comment written through the API while the panel was open appeared without a
  reload (realtime over the bridged WebSocket);
- attachments and avatars render as `blob:` URLs fetched by the host, and a
  256 KB `FormData` upload sent through the bridge returned 200;
- the personal access token never appeared in any webview document.

Not verified here: VS Code Desktop, and a real kanban drag (`.vsix` install and
the bridge were exercised; drag interaction was left to a human).

## Disk cleanup

Reclaimed so far (2026-12-04, `df -h /`):

```
before  /dev/nvme1n1p2  228G  214G   12G  96%  /
after   /dev/nvme1n1p2  228G  213G   13G  95%  /
```

1,151,041,536 bytes (1.07 GiB) freed by deleting `~/.cache/coder`, the old
server's CLI cache. Nothing live used it.

Still held by the old Coder server, and **needs root** because `coder.service`
is a system unit (`/etc/systemd/system/coder.service`, enabled, running):

```bash
sudo systemctl disable --now coder.service
sudo rm -f /etc/systemd/system/coder.service /etc/systemd/system/coder-workspace-proxy.service
sudo rm -f /usr/bin/coder                     # 382 MB binary
sudo systemctl daemon-reload
rm -rf ~/.config/coderv2 ~/.cache/coder       # 155 MB embedded Postgres data
# ~537 MB more back
```

The podman reclaim that looked safe (4.5 GB dangling images, 2.5 GB unused
volumes) is mostly still-held layers of *stopped* containers belonging to other
services, so `podman image prune` removes nothing; deleting those containers is
a separate decision.
