#!/usr/bin/env bash
# Remove the CodeMode plugin. Touches ONLY ~/.gemini/config/plugins/codemode and
# the runner dir; every other agent/plugin in ~/.gemini is left alone.
#
#   bash uninstall.sh            # remove plugin + runner
#   bash uninstall.sh --keep-runner
set -euo pipefail

PLUGIN_DIR="${HOME}/.gemini/config/plugins/codemode"
RUNNER_DIR="${CODEMODE_RUNNER_DIR:-/mnt/workspace/codemode-runner}"
KEEP_RUNNER=0
[ "${1:-}" = "--keep-runner" ] && KEEP_RUNNER=1

if [ -d "$PLUGIN_DIR" ]; then
  rm -rf -- "$PLUGIN_DIR"
  echo "removed plugin  $PLUGIN_DIR"
else
  echo "plugin absent   $PLUGIN_DIR"
fi

if [ "$KEEP_RUNNER" = "1" ]; then
  echo "kept runner     $RUNNER_DIR"
else
  case "$RUNNER_DIR" in
    /mnt/workspace/*) rm -rf -- "$RUNNER_DIR"; echo "removed runner  $RUNNER_DIR" ;;
    *) echo "refusing to remove $RUNNER_DIR (outside /mnt/workspace)" >&2; exit 1 ;;
  esac
fi

if agy agents 2>/dev/null | grep -qw codemode; then
  echo "WARNING: 'agy agents' still lists codemode — restart agy or check for a second definition (~/$HOME/.gemini/agents/codemode.md)" >&2
  exit 1
fi
echo "registry        codemode no longer listed"
