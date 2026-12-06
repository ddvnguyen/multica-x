#!/usr/bin/env bash
# Install or roll back the versioned Multica VSIX on code-server (M-743 slice 4).
#
#   ./scripts/install-vsix.sh <file.vsix> [--restart] [--record <dir>]
#   ./scripts/install-vsix.sh --rollback [--restart] [--record <dir>]
#
# Install always uses `--force`: stamped versions carry month names
# (`0.14.1-26DEC06-1459`) that do not sort as semver prerelease text, so
# "newer wins" cannot be trusted. The previous VSIX is kept under
# ~/.local/share/multica-ide/vsix-history (or --record) with its version, so
# rollback reinstalls the exact file that was there before — no rebuild, no
# version guessing. Prints the installed version at the end; verify with
# `Multica: About Multica` inside the editor.
set -euo pipefail

CODE_BIN="${CODESERVER_BIN:-$HOME/.local/lib/code-server-current/bin/code-server}"
HISTORY="${VSIX_HISTORY:-$HOME/.local/share/multica-ide/vsix-history}"
RESTART=0
MODE="install"
VSIX=""
RECORD=""

while [ $# -gt 0 ]; do
  case "$1" in
    --rollback) MODE="rollback"; shift ;;
    --restart) RESTART=1; shift ;;
    --record) RECORD="$2"; shift 2 ;;
    -h|--help)
      echo "usage: install-vsix.sh <file.vsix> [--restart] [--record <dir>] | install-vsix.sh --rollback [--restart] [--record <dir>]" >&2; exit 0 ;;
    *) VSIX="$1"; shift ;;
  esac
done
if [ -n "$RECORD" ]; then HISTORY="$RECORD"; fi

if [ "$MODE" = "rollback" ]; then
  PREV="$(ls -t "$HISTORY"/*.vsix 2>/dev/null | sed -n '2p')"
  if [ -z "$PREV" ]; then
    echo "no previous VSIX in $HISTORY (need two installs before a rollback)" >&2; exit 1
  fi
  echo "rolling back to: $PREV"
  "$CODE_BIN" --install-extension "$PREV" --force
else
  if [ -z "$VSIX" ]; then echo "need a <file.vsix> or --rollback" >&2; exit 1; fi
  mkdir -p "$HISTORY"
  # Rollback lists by mtime, not by name (month names do not sort as semver
  # prerelease text), so any basename works — keep the file's own.
  cp "$VSIX" "$HISTORY/"
  echo "installing: $VSIX"
  "$CODE_BIN" --install-extension "$VSIX" --force
fi

# The installed version is what the editor reports, not the filename.
"$CODE_BIN" --list-extensions --show-versions 2>/dev/null | grep -i multica || true

if [ "$RESTART" = "1" ]; then
  systemctl --user restart code-server.service
  echo "code-server restarted; reopen http://127.0.0.1:8096"
fi
