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

# State and path lists live only under the root-owned 0700 state dir, never
# under /mnt/workspace (which ddv-writable agent runs control).
out="$(bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -Fq '/var/lib/mmx-containment' || fail "dry-run must default the state dir to /var/lib/mmx-containment"
if echo "$out" | grep -Fq '/mnt/workspace/containment'; then
  fail "dry-run still points state at ddv-writable /mnt/workspace/containment"
fi
grep -Fq 'PHASE1_ROOT="${PHASE1_ROOT:-/var/lib/mmx-containment}"' "$SCRIPT" || fail "default PHASE1_ROOT changed"
if grep -Fq '. "$STATE_FILE"' "$SCRIPT" || grep -Fq '. $STATE_FILE' "$SCRIPT"; then
  fail "rehearse.sh must parse the state file, never source it"
fi
grep -Fq 'state_load()' "$SCRIPT" || fail "state parser missing"
grep -Fq 'containment_require_root_owned_dir "$PHASE1_ROOT"' "$SCRIPT" || fail "state dir ownership check missing"
grep -Fq 'containment_require_root_owned_file "$STATE_FILE"' "$SCRIPT" || fail "state file ownership check missing"
if grep -Fq 'mkdir -p "$PHASE1_ROOT"' "$SCRIPT"; then
  fail "apply must create the state dir as root-owned 0700, not mkdir -p"
fi
pass "state and lists are confined to a root-owned 0700 dir and parsed"

# lib.sh refuses a state dir that is not root-owned (this sandbox dir is
# owned by the test user, not root).
mkdir -p "$TMP/not-root-owned"
if out="$(bash -c '. "$1"; containment_require_root_owned_dir "$2"' _ \
    "$REPO_ROOT/scripts/containment/lib.sh" "$TMP/not-root-owned" 2>&1)"; then
  fail "non-root-owned state dir was accepted"
fi
echo "$out" | grep -q "not root-owned" || fail "refusal did not name ownership: $out"
pass "non-root-owned state dir is refused"

# Root copy must not follow a symlink planted in the Owner's home: the copy
# reads as the owner and refuses symlink sources outright. Source the helper
# functions unprivileged (PHASE1_LIB_ONLY=1) and exercise them directly.
grep -Fq 'runuser -u "$OWNER_USER" -- cat -- "$src"' "$SCRIPT" \
  || fail "copy must read owner files as the owner via runuser cat"
if grep -Fq 'install -m 600' "$SCRIPT"; then
  fail "copy still uses install on owner paths (follows symlinks)"
fi
(
  PHASE1_LIB_ONLY=1
  export PHASE1_LIB_ONLY
  # shellcheck source=/dev/null
  . "$SCRIPT"
  U="$(id -un)"
  OWNER_USER="$U"
  AGENT_USER="$U"
  OWNER_HOME="$TMP/owner"
  AGENT_HOME="$TMP/agent"
  PHASE1_ROOT="$TMP/state"
  STAGE_BIN="$TMP/opt/bin"
  STAGE_LIB="$TMP/opt/lib"
  COPIED_LIST="$TMP/copied-files.txt"
  : > "$COPIED_LIST"
  mkdir -p "$OWNER_HOME/.claude"
  printf 'real-credential' > "$OWNER_HOME/.claude/.credentials.json"
  printf 'TOP-SECRET-OUTSIDE' > "$TMP/outside-secret"
  chmod 600 "$TMP/outside-secret"
  ln -s "$TMP/outside-secret" "$OWNER_HOME/.claude.json"
  CRED_RESULTS=""
  copy_creds_for claude \
    "$OWNER_HOME/.claude/.credentials.json" \
    "$OWNER_HOME/.claude.json"
  [ -f "$AGENT_HOME/.claude/.credentials.json" ] || { echo "FAIL: real credential not copied" >&2; exit 1; }
  [ "$(cat "$AGENT_HOME/.claude/.credentials.json")" = "real-credential" ] || { echo "FAIL: real credential content changed" >&2; exit 1; }
  [ "$(stat -c '%a' "$AGENT_HOME/.claude/.credentials.json")" = "600" ] || { echo "FAIL: copied credential mode is not 600" >&2; exit 1; }
  if [ -e "$AGENT_HOME/.claude.json" ] || [ -L "$AGENT_HOME/.claude.json" ]; then
    echo "FAIL: planted symlink was copied to the agent home" >&2; exit 1
  fi
  if grep -R -Fq 'TOP-SECRET-OUTSIDE' "$AGENT_HOME" 2>/dev/null; then
    echo "FAIL: root-only target content leaked into the agent home" >&2; exit 1
  fi
  printf '%s' "$CRED_RESULTS" | grep -q '1 file(s), 1 path(s) refused' \
    || { echo "FAIL: refused symlink not reported: $CRED_RESULTS" >&2; exit 1; }
  grep -Fq "$AGENT_HOME/.claude/.credentials.json" "$COPIED_LIST" || { echo "FAIL: copied list missing real file" >&2; exit 1; }
  if grep -Fq '.claude.json' "$COPIED_LIST"; then echo "FAIL: refused symlink recorded in copied list" >&2; exit 1; fi
) || fail "planted symlink test failed"
pass "planted symlink in owner home is refused; real credential copied via owner read"

# Tool staging must never copy owner paths as root: binaries are read through
# read_owner_file and package trees through runuser tar.
if grep -Fq 'cp -L --' "$SCRIPT"; then
  fail "stage_binary still copies owner paths as root with cp -L"
fi
grep -Fq 'read_owner_file "$real" "$tmp"' "$SCRIPT" \
  || fail "stage_binary must read the owner binary via read_owner_file"
if grep -Fq 'cp -a -- "$pkg"' "$SCRIPT"; then
  fail "stage_node_package still copies owner package tree as root with cp -a"
fi
grep -Fq 'runuser -u "$OWNER_USER" -- tar -C "$pkg" -cf - .' "$SCRIPT" \
  || fail "stage_node_package must read the owner package tree via runuser tar"
grep -Fq 'tar -C "$tmp" -xf - --no-same-owner --no-same-permissions' "$SCRIPT" \
  || fail "stage_node_package extraction flags missing"
pass "tool staging reads owner binaries and package trees as the owner"

# Exercise stage_tools under umask 077 with a simulated root that delegates
# reads to a runuser which refuses the secret targets (the Owner cannot read
# them), and with a stubbed chown (the unprivileged test cannot chown root).
(
  PHASE1_LIB_ONLY=1
  export PHASE1_LIB_ONLY
  # shellcheck source=/dev/null
  . "$SCRIPT"
  chown() { return 0; }
  id() { if [ "${1:-}" = "-u" ]; then echo 0; else command id "$@"; fi; }
  owner_tool_dirs() { printf '%s\n' "$OWNER_HOME/.local/bin"; }
  OWNER_USER="owner"
  OWNER_HOME="$TMP/stage-owner"
  AGENT_HOME="$TMP/stage-agent"
  PHASE1_ROOT="$TMP/stage-state"
  STAGE_BIN="$TMP/stage-opt/mmx/bin"
  STAGE_LIB="$TMP/stage-opt/mmx/lib"
  STAGED_LIST="$TMP/stage-staged-tools.txt"
  STAGED_TREES="$TMP/stage-staged-trees.txt"
  COPIED_LIST="$TMP/stage-copied.txt"
  : > "$STAGED_LIST"
  : > "$STAGED_TREES"
  : > "$COPIED_LIST"
  STAGED_RESULTS=""
  mkdir -m 755 -p "$TMP/stage-opt" "$OWNER_HOME/.local/bin" \
    "$TMP/secret-tree/bin" "$TMP/normal-pkg/bin" "$TMP/fakebin"
  chmod 0700 "$TMP/stage-opt/mmx" 2>/dev/null || mkdir -m 700 -p "$TMP/stage-opt/mmx"
  printf 'SECRET-BINARY' > "$TMP/root-secret"
  chmod 600 "$TMP/root-secret"
  ln -s "$TMP/root-secret" "$OWNER_HOME/.local/bin/gh"
  printf '#!/bin/sh\necho ok\n' > "$TMP/secret-tree/bin/multica.js"
  printf '{"name":"secret-tree"}\n' > "$TMP/secret-tree/package.json"
  chmod 755 "$TMP/secret-tree/bin/multica.js"
  ln -s "$TMP/secret-tree/bin/multica.js" "$OWNER_HOME/.local/bin/multica"
  printf 'CADDY-BINARY' > "$OWNER_HOME/.local/bin/caddy"
  printf '#!/bin/sh\necho ok\n' > "$TMP/normal-pkg/bin/opencode.js"
  printf '{"name":"normal-pkg"}\n' > "$TMP/normal-pkg/package.json"
  chmod 755 "$TMP/normal-pkg/bin/opencode.js"
  ln -s "$TMP/normal-pkg/bin/opencode.js" "$OWNER_HOME/.local/bin/opencode"
  cat > "$TMP/fakebin/runuser" <<'EOF'
#!/bin/bash
# Fake runuser: refuse root-only targets, run anything else as the caller.
shift 3
case "$*" in
  "cat -- "*root-secret|"tar -C "*secret-tree*)
    echo "fake runuser: permission denied" >&2; exit 1 ;;
esac
exec "$@"
EOF
  chmod 755 "$TMP/fakebin/runuser"
  PATH="$TMP/fakebin:$PATH"
  old_umask="$(umask)"
  umask 077
  stage_tools 2>"$TMP/stage-tools.err" || { cat "$TMP/stage-tools.err" >&2; echo "FAIL: stage_tools failed" >&2; exit 1; }
  umask "$old_umask"
  [ -d "$STAGE_BIN" ] || { echo "FAIL: stage_tools did not create STAGE_BIN" >&2; exit 1; }
  # Both a pre-existing 0700 parent and a freshly created one must be 0755.
  [ "$(stat -c '%a' "$TMP/stage-opt/mmx")" = 755 ] || {
    echo "FAIL: pre-existing 0700 staged parent still $(stat -c '%a' "$TMP/stage-opt/mmx")" >&2; exit 1;
  }
  [ "$(stat -c '%a' "$STAGE_BIN")" = 755 ] || { echo "FAIL: STAGE_BIN is not 0755" >&2; exit 1; }
  [ "$(stat -c '%a' "$STAGE_LIB")" = 755 ] || { echo "FAIL: STAGE_LIB is not 0755" >&2; exit 1; }
  [ -x "$STAGE_BIN/caddy" ] || { echo "FAIL: owner binary caddy not staged executable" >&2; exit 1; }
  [ "$(cat "$STAGE_BIN/caddy")" = "CADDY-BINARY" ] || { echo "FAIL: caddy content changed" >&2; exit 1; }
  [ -f "$STAGE_LIB/opencode/package.json" ] || { echo "FAIL: owner package opencode not staged" >&2; exit 1; }
  [ -x "$STAGE_BIN/opencode" ] || { echo "FAIL: opencode wrapper not executable" >&2; exit 1; }
  [ "$(sed -n '2p' "$STAGE_BIN/opencode")" = "exec \"$STAGE_BIN/node\" \"$STAGE_LIB/opencode/bin/opencode.js\" \"\$@\"" ] || {
    echo "FAIL: opencode wrapper target wrong: $(sed -n '2p' "$STAGE_BIN/opencode")" >&2; exit 1;
  }
  if [ -e "$STAGE_BIN/gh" ] || [ -e "$STAGE_LIB/multica" ] || [ -e "$STAGE_BIN/multica" ]; then
    echo "FAIL: secret owner symlink target was staged" >&2; exit 1
  fi
  if grep -R -Fq 'SECRET-BINARY' "$TMP/stage-opt" 2>/dev/null; then
    echo "FAIL: root-only secret leaked into staged tools" >&2; exit 1
  fi
  printf '%s' "$STAGED_RESULTS" | grep -Fq 'gh: SKIPPED' || {
    echo "FAIL: refused binary not reported: $STAGED_RESULTS" >&2; exit 1;
  }
  printf '%s' "$STAGED_RESULTS" | grep -Fq 'multica: SKIPPED' || {
    echo "FAIL: refused package not reported: $STAGED_RESULTS" >&2; exit 1;
  }
  grep -Fq "$STAGE_BIN/caddy" "$STAGED_LIST" || { echo "FAIL: caddy missing from STAGED_LIST" >&2; exit 1; }
  grep -Fq "$STAGE_LIB/opencode" "$STAGED_TREES" || { echo "FAIL: opencode missing from STAGED_TREES" >&2; exit 1; }

  # Fresh staged parent created under umask 077 must also be traversable.
  mkdir -m 755 -p "$TMP/stage-opt2"
  STAGE_BIN="$TMP/stage-opt2/mmx/bin"
  STAGE_LIB="$TMP/stage-opt2/mmx/lib"
  : > "$STAGED_LIST"
  : > "$STAGED_TREES"
  STAGED_RESULTS=""
  old_umask="$(umask)"
  umask 077
  stage_tools 2>"$TMP/stage-tools2.err" || { cat "$TMP/stage-tools2.err" >&2; echo "FAIL: stage_tools (fresh dir) failed" >&2; exit 1; }
  umask "$old_umask"
  for d in "$TMP/stage-opt2/mmx" "$STAGE_BIN" "$STAGE_LIB"; do
    [ "$(stat -c '%a' "$d")" = 755 ] || {
      echo "FAIL: fresh staged dir $d mode $(stat -c '%a' "$d"), expected 0755" >&2; exit 1;
    }
  done
) || fail "owner-read tool staging test failed"
pass "tool staging reads owner paths as the owner, refuses secret targets, and keeps staged dirs traversable"

echo "ALL REHEARSE TESTS PASSED"
