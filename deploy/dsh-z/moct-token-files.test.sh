#!/usr/bin/env bash
# Tests for the M-1167 MOCT credential-file derivation
# (deploy/dsh-z/moct-token-files.mjs + emit_moct_token_files in
# credential-refs.sh). Everything runs in a sandbox under the repo dir; never
# touches the lane.
set -euo pipefail
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DEPLOY_DIR="$REPO_ROOT/deploy/dsh-z"
SANDBOX="$(mktemp -d "$REPO_ROOT/.moct-token-files-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }

export LANE_ROOT="$SANDBOX/lane"
mkdir -p "$LANE_ROOT/data"
export MOCT_TOKEN_SOURCE_FILE="$LANE_ROOT/data/moct-team-tokens.json"
export MOCT_HUMAN_TOKENS_FILE="$LANE_ROOT/data/moct-human-tokens.json"
export MOCT_AGENT_TOKENS_FILE="$LANE_ROOT/data/moct-agent-tokens.json"
# shellcheck source=credential-refs.sh
. "$DEPLOY_DIR/credential-refs.sh"

# --- 1: missing source writes empty maps (fail closed) and warns
out="$(emit_moct_token_files 2>&1)"
grep -q "empty credential maps" <<<"$out" || fail "missing source did not warn: $out"
[ "$(node --input-type=commonjs -e 'const fs=require("node:fs");console.log(JSON.stringify(JSON.parse(fs.readFileSync(process.argv[1],"utf8"))))' "$MOCT_HUMAN_TOKENS_FILE")" = "{}" ] \
  || fail "missing source did not write an empty human map"
[ "$(node --input-type=commonjs -e 'const fs=require("node:fs");console.log(JSON.stringify(JSON.parse(fs.readFileSync(process.argv[1],"utf8"))))' "$MOCT_AGENT_TOKENS_FILE")" = "{}" ] \
  || fail "missing source did not write an empty agent map"
[ "$(stat -c %a "$MOCT_HUMAN_TOKENS_FILE")" = "600" ] || fail "human map not mode 600"
[ "$(stat -c %a "$MOCT_AGENT_TOKENS_FILE")" = "600" ] || fail "agent map not mode 600"

# --- 2: valid store derives the two id -> token views and rejects bad entries
HUMAN_OWNER_TOKEN="human-owner-token-0123456789abcdef0123456789"
HUMAN_ADMIN_TOKEN="human-admin-token-0123456789abcdef0123456789"
AGENT_A_TOKEN="agent-a-token-0123456789abcdef0123456789abcd"
AGENT_B_TOKEN="agent-b-token-0123456789abcdef0123456789abcd"
HUMAN_ID="multica:user:11111111-1111-4111-8111-111111111111"
ADMIN_ID="multica:user:22222222-2222-4222-8222-222222222222"
AGENT_A_ID="multica:agent:33333333-3333-4333-8333-333333333333"
AGENT_B_ID="multica:agent:44444444-4444-4444-8444-444444444444"
node --input-type=commonjs - "$MOCT_TOKEN_SOURCE_FILE" <<EOF
const fs = require("node:fs");
const store = {
  "$HUMAN_OWNER_TOKEN": { kind: "human", id: "$HUMAN_ID", isOwner: true },
  "$HUMAN_ADMIN_TOKEN": { kind: "human", id: "$ADMIN_ID" },
  "$AGENT_A_TOKEN": { kind: "member", id: "$AGENT_A_ID" },
  "$AGENT_B_TOKEN": { kind: "member", id: "$AGENT_B_ID" },
  "too-short": { kind: "human", id: "multica:user:55555555-5555-4555-8555-555555555555" },
  "bad whitespace token 0123456789abcdef0123456789": { kind: "human", id: "multica:user:66666666-6666-4666-8666-666666666666" },
  "bad-kind-token-0123456789abcdef0123456789": { kind: "robot", id: "$AGENT_A_ID" },
  "bad-prefix-token-0123456789abcdef0123456789": { kind: "member", id: "$HUMAN_ID" },
  "member-owner-token-0123456789abcdef0123456789": { kind: "member", id: "multica:agent:77777777-7777-4777-8777-777777777777", isOwner: true },
  "non-object-token-0123456789abcdef0123456789": "not-an-object",
  // duplicate id for HUMAN_ADMIN_TOKEN: skipped, first entry wins
  "dup-admin-token-0123456789abcdef0123456789": { kind: "human", id: "$ADMIN_ID" }
};
fs.writeFileSync(process.argv[2], JSON.stringify(store, null, 2) + "\n", { mode: 0o600 });
EOF
chmod 600 "$MOCT_TOKEN_SOURCE_FILE"

out="$(emit_moct_token_files 2>&1)"
grep -q "skipped 7 invalid or duplicate token entries" <<<"$out" || fail "unexpected warning: $out"
for secret in "$HUMAN_OWNER_TOKEN" "$HUMAN_ADMIN_TOKEN" "$AGENT_A_TOKEN" "$AGENT_B_TOKEN" \
  "too-short" "bad whitespace token" "bad-kind-token" "bad-prefix-token" "member-owner-token" "dup-admin-token"; do
  if grep -q -- "$secret" <<<"$out"; then fail "helper output leaked a token"; fi
done

node --input-type=commonjs - "$MOCT_HUMAN_TOKENS_FILE" "$MOCT_AGENT_TOKENS_FILE" \
  "$HUMAN_OWNER_TOKEN" "$HUMAN_ADMIN_TOKEN" "$AGENT_A_TOKEN" "$AGENT_B_TOKEN" \
  "$HUMAN_ID" "$ADMIN_ID" "$AGENT_A_ID" "$AGENT_B_ID" <<'EOF'
const fs = require("node:fs");
const [humanPath, agentPath, ownerTok, adminTok, aTok, bTok, humanId, adminId, aId, bId] = process.argv.slice(2);
const humans = JSON.parse(fs.readFileSync(humanPath, "utf8"));
const agents = JSON.parse(fs.readFileSync(agentPath, "utf8"));
const expect = (cond, msg) => { if (!cond) { console.error("FAIL: " + msg); process.exit(1); } };
expect(JSON.stringify(Object.keys(humans).sort()) === JSON.stringify([humanId, adminId].sort()), "human ids: " + JSON.stringify(humans));
expect(humans[humanId] === ownerTok, "owner token mismatch");
expect(humans[adminId] === adminTok, "admin token mismatch (first entry must win)");
expect(JSON.stringify(Object.keys(agents).sort()) === JSON.stringify([aId, bId].sort()), "agent ids: " + JSON.stringify(agents));
expect(agents[aId] === aTok, "agent a token mismatch");
expect(agents[bId] === bTok, "agent b token mismatch");
EOF
[ "$(stat -c %a "$MOCT_HUMAN_TOKENS_FILE")" = "600" ] || fail "human map not mode 600 after derive"
[ "$(stat -c %a "$MOCT_AGENT_TOKENS_FILE")" = "600" ] || fail "agent map not mode 600 after derive"

# --- 3: rerun is idempotent and keeps the source untouched
before_human="$(cat "$MOCT_HUMAN_TOKENS_FILE")"
before_source="$(cat "$MOCT_TOKEN_SOURCE_FILE")"
emit_moct_token_files >/dev/null 2>&1
[ "$(cat "$MOCT_HUMAN_TOKENS_FILE")" = "$before_human" ] || fail "rerun changed the human map"
[ "$(cat "$MOCT_TOKEN_SOURCE_FILE")" = "$before_source" ] || fail "rerun changed the source store"

# --- 4: malformed source fails loudly and leaves the derived files untouched
printf '{ not json' > "$MOCT_TOKEN_SOURCE_FILE"
if out="$(emit_moct_token_files 2>&1)"; then
  fail "malformed source must exit non-zero"
fi
grep -q "not valid JSON" <<<"$out" || fail "malformed source did not explain the refusal: $out"
[ "$(cat "$MOCT_HUMAN_TOKENS_FILE")" = "$before_human" ] || fail "malformed source overwrote the human map"
printf '[]\n' > "$MOCT_TOKEN_SOURCE_FILE"
if emit_moct_token_files >/dev/null 2>&1; then
  fail "non-object source must exit non-zero"
fi
printf '%s' "$before_source" > "$MOCT_TOKEN_SOURCE_FILE"

# --- 5: the daemon env emitter writes only paths, never JSON or tokens
LANE_MOCT_BASE_URL="http://127.0.0.1:8310" LANE_ROOT="$LANE_ROOT" \
  MOCT_AGENT_TOKENS_FILE="$MOCT_AGENT_TOKENS_FILE" \
  bash -c '. "$1"; emit_moct_daemon_env' _ "$DEPLOY_DIR/credential-refs.sh" > "$SANDBOX/daemon-env"
printf 'MOCT_BASE_URL=http://127.0.0.1:8310\nMOCT_AGENT_TOKENS_FILE=%s\n' "$MOCT_AGENT_TOKENS_FILE" > "$SANDBOX/daemon-env.expected"
diff -u "$SANDBOX/daemon-env.expected" "$SANDBOX/daemon-env" || fail "daemon env emitter output mismatch"
if grep -q "$AGENT_A_TOKEN" "$SANDBOX/daemon-env"; then fail "daemon env leaked a token"; fi

# --- 6: both daemon write blocks in deploy.sh and sync-runtime-config.sh share
# the emitter, and all three env files point at *_FILE paths (no JSON in env)
deploy="$DEPLOY_DIR/deploy.sh"
[ "$(grep -c 'emit_moct_daemon_env' "$deploy")" = "2" ] \
  || fail "deploy.sh must emit the MOCT daemon env from both daemon write blocks (phase 6 and phase 9)"
grep -q 'MOCT_HUMAN_TOKENS_FILE=' "$deploy" || fail "deploy.sh does not emit MOCT_HUMAN_TOKENS_FILE for multica-be"
grep -q 'MOCT_TEAM_TOKENS_FILE=' "$deploy" || fail "deploy.sh does not emit MOCT_TEAM_TOKENS_FILE for moct-be"
grep -q 'emit_moct_daemon_env' "$DEPLOY_DIR/sync-runtime-config.sh" \
  || fail "sync-runtime-config.sh does not share emit_moct_daemon_env"
if grep -nE 'MOCT_(TEAM|HUMAN|AGENT)_TOKENS=' "$deploy" "$DEPLOY_DIR/sync-runtime-config.sh" "$DEPLOY_DIR/dsh-z.env"; then
  fail "raw MOCT token JSON must not be written to an env line"
fi

echo "PASS"
