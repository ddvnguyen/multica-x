#!/usr/bin/env bash
# scripts/containment/rehearse.test.sh — tests for the phase-1 rehearsal script (M-1142).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/containment/rehearse.sh"

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "PASS: $*"; }

# no arg is a usage error
if bash "$SCRIPT" >/dev/null 2>&1; then fail "expected usage error with no arg"; fi
pass "usage error with no arg"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# dry-run prints the plan, includes the M-988 not-run note, and creates nothing
out="$(PHASE1_ROOT="$TMP/phase1" bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -q "M-1142 phase-1 rehearsal plan" || fail "dry-run missing header"
echo "$out" | grep -q "mmx-agent, mmx-ops" || fail "dry-run missing users"
echo "$out" | grep -q "M-988" || fail "dry-run missing M-988 push/PR not-run note"
echo "$out" | grep -q "network namespace" || fail "dry-run missing netns plan"
echo "$out" | grep -q 'iifname "mmx-ag0" drop' || fail "dry-run missing netns default-deny"
echo "$out" | grep -q 'tcp dport { 3701, 3702, 8310 } accept' || fail "dry-run missing netns allowlist"
echo "$out" | grep -q "freebuff: NOT RUN" || fail "dry-run missing Freebuff not-run note"
[ ! -e "$TMP/phase1" ] || fail "dry-run created the phase-1 directory"
pass "dry-run prints the plan and changes nothing"

# --status is read-only and reports absence
out="$(PHASE1_ROOT="$TMP/phase1" bash "$SCRIPT" --status 2>&1)"
echo "$out" | grep -q "no phase-1 state" || fail "status should report no state"
echo "$out" | grep -q "netns mmx-agent: absent" || fail "status should report absent netns"
[ ! -e "$TMP/phase1" ] || fail "status created the phase-1 directory"
pass "status is read-only"

# --apply and --undo require root
if [ "$(id -u)" -ne 0 ]; then
  for flag in --apply --undo; do
    if out="$(PHASE1_ROOT="$TMP/phase1" bash "$SCRIPT" "$flag" 2>&1)"; then
      fail "$flag should require root"
    fi
    echo "$out" | grep -q "must run as root" || fail "$flag refusal message missing"
  done
  pass "apply and undo require root"
else
  pass "root guard skipped (running as root)"
fi

# credential scope: only named credential/config files, never a whole tree
for bad in \
  'copy_creds_for claude "$OWNER_HOME/.claude"' \
  'copy_creds_for opencode "$OWNER_HOME/.local/share/opencode"' \
  'copy_creds_for codebuddy "$OWNER_HOME/.codebuddy"' \
  'copy_creds_for antigravity "$OWNER_HOME/.antigravity"' \
  'copy_creds_for pi "$OWNER_HOME/.pi"'; do
  if grep -Fq "$bad" "$SCRIPT"; then fail "rehearse.sh copies a whole tree: $bad"; fi
done
for want in \
  '"$OWNER_HOME/.claude/.credentials.json"' \
  '"$OWNER_HOME/.claude.json"' \
  '"$OWNER_HOME/.local/share/opencode/auth.json"' \
  '"$OWNER_HOME/.codebuddy/settings.json"' \
  '"$OWNER_HOME/.gemini/antigravity-cli/antigravity-oauth-token"' \
  '"$OWNER_HOME/.pi/agent/auth.json"'; do
  grep -Fq "$want" "$SCRIPT" || fail "explicit credential path missing: $want"
done
if grep -Fq 'copy_creds_for freebuff' "$SCRIPT"; then
  fail "phase 1 must not copy Freebuff profile trees"
fi
pass "credential copy is limited to explicit files"

# Node CLI packages are staged with their package roots and a node wrapper,
# not copied as a bare script.
grep -Fq 'stage_node_package()' "$SCRIPT" || fail "node package staging helper missing"
grep -Fq 'STAGE_LIB' "$SCRIPT" || fail "stage lib path missing"
grep -Fq 'BindReadOnlyPaths=$resolv_src:$resolv_dest' "$SCRIPT" || fail "unit must bind its own resolv.conf"
pass "node packages and namespace resolv.conf are handled"

echo "ALL REHEARSE TESTS PASSED"
