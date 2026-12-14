#!/usr/bin/env bash
# Update code-server in place, keeping the previous version for rollback.
#
# code-server has no in-product updater (it only toasts weekly). This is what
# `Multica: Update VS Code Server` runs from inside the editor, and what a
# person can run over SSH: it swaps the versioned install behind the `current`
# symlink, restarts the user unit, and puts the old version back if the new one
# does not answer /healthz.
set -euo pipefail

VERSIONS="${HOME}/.local/lib/code-server-versions"
CURRENT="${HOME}/.local/lib/code-server-current"
SERVICE="${CODESERVER_SERVICE:-code-server.service}"
HEALTH="${CODESERVER_HEALTH:-http://127.0.0.1:8097/healthz}"
# Pin a release ("v4.146.0") instead of taking the latest, and to rehearse the
# rollback branch against a deliberately broken build. Empty means latest.
PINNED_TAG="${CODESERVER_TAG:-}"

log() { printf '%s %s\n' "$(date -Is)" "$*"; }

previous=""
if [ -L "$CURRENT" ]; then
  previous="$(readlink -f "$CURRENT")"
fi

tag="$PINNED_TAG"
if [ -z "$tag" ]; then
  tag="$(curl -fsSL https://api.github.com/repos/coder/code-server/releases/latest \
    | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
fi
if [ -z "$tag" ]; then
  log "could not read the latest code-server release"
  exit 1
fi
version="${tag#v}"
target="${VERSIONS}/${version}"

if [ ! -x "${target}/bin/code-server" ]; then
  log "downloading code-server ${version}"
  mkdir -p "${target}"
  curl -fsSL "https://github.com/coder/code-server/releases/download/${tag}/code-server-${version}-linux-amd64.tar.gz" \
    | tar -xz -C "${target}" --strip-components=1
fi

log "switching to ${version}"
ln -sfn "${target}" "${CURRENT}"
systemctl --user restart "${SERVICE}"

for _ in $(seq 1 30); do
  if curl -fsS -o /dev/null "${HEALTH}"; then
    log "code-server ${version} healthy"
    exit 0
  fi
  sleep 1
done

log "code-server ${version} did not become healthy"
if [ -n "$previous" ] && [ -x "${previous}/bin/code-server" ]; then
  log "rolling back to ${previous}"
  ln -sfn "${previous}" "${CURRENT}"
  systemctl --user restart "${SERVICE}"
fi
exit 1
