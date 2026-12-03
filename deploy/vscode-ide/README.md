# VS Code service (M-719)

`code-server` as a **user** systemd unit on this host, bound to `127.0.0.1:8096`.
It is reached over the **tailnet at a root origin**, which is the only exposure
that works:

```bash
sudo tailscale serve --bg --https=8443 http://127.0.0.1:8096
# -> https://ddv-server-00.zubron-denebola.ts.net:8443/
```

**Why not the portal's `/p/8096/` path gateway** (tried 2026-12-04): code-server
must be proxied at the root. Its workbench resolves relative URLs against the
document and then navigates the document to `/`, so a path prefix escapes to the
portal root and every asset misses. Its own docs say the same: *"code-server
always listens at the root, you need a reverse proxy to rewrite the path."* A
portal tab for this service would need a dedicated hostname (Cloudflare ingress +
Access), not a gateway path.

The tailnet origin must be HTTPS, not the tailnet IP over plain HTTP: webview
panels rely on a service worker, which browsers only provide in a secure
context.

Why code-server and not another VS Code server:

| | code-server 4.146 | `code serve-web` 1.149 | openvscode-server 1.109.5 |
| --- | --- | --- | --- |
| Serves under a path prefix without a base-path flag | yes (all URLs relative) | needs `--server-base-path` and a prefix-preserving proxy | needs `--server-base-path` |
| Password auth built in | yes | connection token only | none |
| License | MIT | proprietary, single-user internal only | MIT |
| Marketplace | Open VSX | Microsoft (proprietary extensions) | Open VSX |
| Still released | yes | yes | no release since 2026-02 |

The extension's `engines.vscode` is `^1.100`, so code-server's Code 1.146 runs
it, and VSIX installs come from Open VSX or an unpacked directory.

## Layout

```
~/.local/lib/code-server-versions/<version>/   versioned installs
~/.local/lib/code-server-current ->            active version
~/.config/code-server/config.yaml              bind address + password (0600)
~/.config/code-server/multica.env              MULTICA_VSCODE_TOKEN (0600)
~/.config/systemd/user/code-server.service     the unit (this directory)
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

# 1. The unit and the updater.
install -Dm644 deploy/vscode-ide/code-server.service ~/.config/systemd/user/code-server.service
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
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8096/healthz
```

## Extensions

The Multica extension installs from a VSIX (the build produces one) or from a
directory placed in code-server's extensions dir:

```bash
pnpm -C packages/vscode-extension build
~/.local/lib/code-server-current/bin/code-server --install-extension \
  packages/vscode-extension/multica-vscode-0.1.0.vsix --force
systemctl --user restart code-server.service
```

## Updates

From the editor: Command Palette → **Multica: Update VS Code Server**. It runs
`multica.updateCommand` detached, so the restart that follows does not kill the
command that asked for it.

From a shell: `bash ~/.local/share/multica-ide/update.sh`.

Either way the previous version stays on disk; the script rolls back if the new
build does not answer `/healthz` within 30 seconds.

## Verified (2026-12-04, code-server 4.146.0 / Code 1.146.0)

Driven through a real Chromium over CDP against this unit:

- board panel renders live workspace data;
- `Multica: Open Issue…` opens M-719 in its own tab (title and body correct);
- a comment written through the API while the panel was open appeared without a
  reload (realtime over the bridged WebSocket);
- attachments and avatars render as `blob:` URLs fetched by the host, and a
  256 KB `FormData` upload sent through the bridge returned 200;
- the personal access token never appeared in any webview document.

Not verified here: VS Code Desktop, and a real kanban drag (`.vsix` install and
the bridge were exercised; drag interaction was left to a human).

## Disk cleanup (deferred)

Deleting the old Coder server needs root for its system unit:
`sudo systemctl disable --now coder.service && sudo rm /etc/systemd/system/coder.service`,
then `rm -rf ~/.config/coderv2 ~/.cache/coder` (~1.3 GB). The podman reclaim that
looked safe (4.5 GB dangling images, 2.5 GB unused volumes) is mostly still-held
layers of *stopped* containers belonging to other services, so `podman image
prune` removes nothing; deleting those containers is a separate decision.
