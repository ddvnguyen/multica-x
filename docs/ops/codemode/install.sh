#!/usr/bin/env bash
# CodeMode plugin installer (ddv-server). Idempotent: safe to re-run.
#
#   bash install.sh            # install or update
#   bash install.sh --check    # verify only, no changes
#
# Layout:
#   $HOME/.gemini/config/plugins/codemode/   plugin.json, agents/, skills/
#   /mnt/workspace/codemode-runner/          runner + node_modules + logs (never /tmp, never root disk)
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PLUGIN_DIR="${HOME}/.gemini/config/plugins/codemode"
RUNNER_DIR="${CODEMODE_RUNNER_DIR:-/mnt/workspace/codemode-runner}"
NODE_BIN="${CODEMODE_NODE_BIN:-/home/ddv/.nvm/versions/node/v24.15.0/bin}"
CHECK_ONLY=0
[ "${1:-}" = "--check" ] && CHECK_ONLY=1

say() { printf '%s\n' "$*"; }
die() { printf 'ERROR: %s\n' "$*" >&2; exit 1; }

# 1. node 24 must exist (runner engines: ^24.22.3 || >=26.13.1; isolated-vm ABI)
[ -x "$NODE_BIN/node" ] || die "node not found at $NODE_BIN (set CODEMODE_NODE_BIN)"
NODE_V="$("$NODE_BIN/node" -v)"
case "$NODE_V" in
  v24.*) ;;
  *) die "node 24 required, found $NODE_V (isolated-vm has no prebuild for other ABIs on this host)" ;;
esac
say "node            $NODE_V"

# 2. all mutable state stays on /mnt/workspace
case "$RUNNER_DIR" in
  /mnt/workspace/*) ;;
  *) die "runner dir must be under /mnt/workspace (got $RUNNER_DIR)" ;;
esac

if [ "$CHECK_ONLY" = "1" ]; then
  "$NODE_BIN/node" "$RUNNER_DIR/codemode.mjs" doctor
  exit $?
fi

# 3. runner
mkdir -p "$RUNNER_DIR/logs" "$RUNNER_DIR/utcp-home"
install -m 0755 "$HERE/runner/codemode.mjs" "$RUNNER_DIR/codemode.mjs"
install -m 0644 "$HERE/runner/package.json" "$RUNNER_DIR/package.json"

NPM_CONFIG_CACHE="$RUNNER_DIR/.npm-cache" "$NODE_BIN/npm" install \
  --prefix "$RUNNER_DIR" --no-audit --no-fund --loglevel=error
say "runner          $RUNNER_DIR"

# 4. plugin (agents + skills + manifest)
mkdir -p "$PLUGIN_DIR/agents" "$PLUGIN_DIR/skills/codemode-runner"
install -m 0644 "$HERE/plugin/plugin.json" "$PLUGIN_DIR/plugin.json"
install -m 0644 "$HERE/plugin/agents/codemode.md" "$PLUGIN_DIR/agents/codemode.md"
install -m 0644 "$HERE/plugin/agents/codemode-dev.md" "$PLUGIN_DIR/agents/codemode-dev.md"
install -m 0644 "$HERE/plugin/skills/codemode-runner/SKILL.md" "$PLUGIN_DIR/skills/codemode-runner/SKILL.md"
say "plugin          $PLUGIN_DIR"

# 5. registry check
if agy agents 2>/dev/null | grep -qw codemode && agy agents 2>/dev/null | grep -qw codemode-dev; then
  say "registry        codemode, codemode-dev listed by 'agy agents'"
else
  die "agy does not list codemode and codemode-dev (plugin not discovered) — run 'agy agents' to inspect"
fi

# 6. doctor
"$NODE_BIN/node" "$RUNNER_DIR/codemode.mjs" doctor
