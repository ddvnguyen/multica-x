# Shared helper: project the lane's credential refs ($LANE_HOME/.credentials.yaml
# `refs:` block) into an env-file body. Sourced by deploy.sh and
# sync-runtime-config.sh so both use one code path (M-103, M-126).
#
# Values go straight into the 0600 file and are never passed through log().
# Usage: source this file (with LANE_HOME set), then call emit_lane_credential_refs.

emit_lane_credential_refs() {
  [ -f "$LANE_HOME/.credentials.yaml" ] || return 0
  awk '
    /^refs:[[:space:]]*$/      { in_refs = 1; next }
    in_refs && /^[^[:space:]]/ { in_refs = 0 }
    in_refs && /^  [A-Za-z_][A-Za-z0-9_]*:[[:space:]]/ {
      line = $0
      sub(/^  /, "", line)
      key = line; sub(/:[[:space:]].*$/, "", key)
      val = line; sub(/^[^:]*:[[:space:]]*/, "", val)
      if (val ~ /^".*"$/) { sub(/^"/, "", val); sub(/"$/, "", val) }
      if (length(val) > 0) print key "=" val
    }
  ' "$LANE_HOME/.credentials.yaml"
}

# --- M-1167: MOCT team credentials -----------------------------------------
# The lane keeps one canonical 0600 identity-token store (MOCT_TOKEN_SOURCE_FILE,
# moct-be's MOCT_TEAM_TOKENS shape: raw token -> {kind, id, isOwner?}). These
# helpers derive the two id -> token views the other processes read and emit
# the env lines that point at the files. Env files carry only paths: raw JSON
# tokens never ride a systemd EnvironmentFile line (quoting is fragile) and are
# never echoed by these helpers. A missing store writes empty maps so every
# process fails closed and logs its own warning.

emit_moct_token_files() {
  local helper_dir src human agent
  helper_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
  src="${MOCT_TOKEN_SOURCE_FILE:-$LANE_ROOT/data/moct-team-tokens.json}"
  human="${MOCT_HUMAN_TOKENS_FILE:-$LANE_ROOT/data/moct-human-tokens.json}"
  agent="${MOCT_AGENT_TOKENS_FILE:-$LANE_ROOT/data/moct-agent-tokens.json}"
  node "$helper_dir/moct-token-files.mjs" "$src" "$human" "$agent"
}

# The MOCT lines shared by every writer of multica-daemon-z.env (deploy.sh
# phase 6 and phase 9, sync-runtime-config.sh) so the two write paths cannot
# drift.
emit_moct_daemon_env() {
  if [ -n "${LANE_MOCT_BASE_URL:-}" ]; then
    echo "MOCT_BASE_URL=$LANE_MOCT_BASE_URL"
  fi
  echo "MOCT_AGENT_TOKENS_FILE=${MOCT_AGENT_TOKENS_FILE:-$LANE_ROOT/data/moct-agent-tokens.json}"
}