#!/usr/bin/env bash
# komodo-deploy-daemons tests (M-1288): dry-run validates SHA/CI and probes
# every host without mutating anything; dry_run=0 builds one binary per arch,
# rolls out ddv-server (dsh generation + main daemon), mi12s-server-02 and
# flip5-server-03, keeps .bak copies, and verifies runtime heartbeats.
# Every external command (git, gh, node, go, ssh, scp, curl, systemctl,
# multica) is stubbed; no real host is touched.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/komodo-deploy-daemons.sh"
SANDBOX="$(mktemp -d "$REPO_ROOT/.komodo-deploy-daemons-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
assert_contains() { grep -qF -- "$2" "$1" || fail "expected '$2' in $1"; }
assert_not_contains() { ! grep -qF -- "$2" "$1" || fail "did not expect '$2' in $1"; }

TEST_SHA=0123456789abcdef0123456789abcdef01234567
TEST_TAG=0.17.4-012345678-26DEC30-1800
export TEST_SHA TEST_TAG

STUB_BIN="$SANDBOX/bin"
HOME_DIR="$SANDBOX/home"
STUB_STATE="$SANDBOX/state"
STUB_LOG="$SANDBOX/calls.log"
export STUB_STATE STUB_LOG TEST_TAG TEST_SHA
mkdir -p "$STUB_BIN" "$STUB_STATE" "$HOME_DIR/.local/bin" "$HOME_DIR/.multica"

# Local ddv-server fixtures.
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$HOME_DIR/.local/bin/multica"
chmod +x "$HOME_DIR/.local/bin/multica"
printf '{"port":29990,"token":"ddv-tok"}\n' > "$HOME_DIR/.multica/daemon-drain.json"
printf '{"token":"mul_fake"}\n' > "$HOME_DIR/.multica/config.json"

export HOME="$HOME_DIR"
export DSH_RUNTIME_ROOT="$SANDBOX/dsh-runtime"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user"
mkdir -p "$DSH_RUNTIME_ROOT/gens/1"
printf '{"port":29997,"token":"tok-gen1","instance_id":"inst-1","daemon_id":"did","generation":"1"}\n' \
  > "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf 'CUSTOM_INHERITED=keep-me\nMULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces\nTMPDIR=/old/tmp\nPATH=/old/bin:/usr/bin\n' \
  > "$DSH_RUNTIME_ROOT/gens/1/env"

# Fake remote binaries and drain files.
REMOTE_BIN="$SANDBOX/remote/multica"
mkdir -p "$SANDBOX/remote" "$SANDBOX/mi-home/.multica" "$SANDBOX/flip-home/.multica/profiles/z"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
chmod +x "$REMOTE_BIN"
printf '{"port":29995,"token":"tok-mi"}\n' > "$SANDBOX/mi-home/.multica/daemon-drain.json"
printf '{"port":29996,"token":"tok-flip"}\n' > "$SANDBOX/flip-home/.multica/profiles/z/daemon-drain.json"
export MULTICA_REMOTE_BIN="$REMOTE_BIN"
export MULTICA_KOMODO_TMPDIR="$SANDBOX/tmp"
export MULTICA_CLI_BIN="$STUB_BIN/multica"
export MULTICA_DRAIN_SECONDS=10
export MULTICA_WAIT_SECONDS=10
export MULTICA_VERIFY_SECONDS=0

cat > "$STUB_BIN/git" <<'EOF'
#!/usr/bin/env bash
printf 'git %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  *"merge-base --is-ancestor"*) [[ "${TEST_NOT_ANCESTOR:-0}" == 1 ]] && exit 1; exit 0 ;;
esac
if [[ "${1:-}" == worktree && "${2:-}" == add ]]; then
  args=("$@")
  src="${args[$((${#args[@]}-2))]}"
  mkdir -p "$src/server"
fi
exit 0
EOF
cat > "$STUB_BIN/gh" <<'EOF'
#!/usr/bin/env bash
printf 'gh %s\n' "$*" >> "$STUB_LOG"
printf '[{"headSha":"%s"}]\n' "$TEST_SHA"
EOF
cat > "$STUB_BIN/node" <<'EOF'
#!/usr/bin/env bash
printf 'node %s\n' "$*" >> "$STUB_LOG"
if [[ "$*" == *mmx-version.mjs* ]]; then printf '%s\n' "$TEST_TAG"; exit 0; fi
exit 0
EOF
cat > "$STUB_BIN/go" <<'EOF'
#!/usr/bin/env bash
orig="$*"
out=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
printf 'go build GOARCH=%s cwd=%s args=%s\n' "${GOARCH:-}" "$PWD" "$orig" >> "$STUB_LOG"
[ -n "$out" ] || exit 2
mkdir -p "$(dirname "$out")"
cat > "$out" <<BIN
#!/usr/bin/env bash
echo "multica $TEST_TAG (commit: $TEST_SHA, built: test)"
BIN
chmod +x "$out"
EOF
cat > "$STUB_BIN/scp" <<'EOF'
#!/usr/bin/env bash
printf 'scp %s\n' "$*" >> "$STUB_LOG"
EOF
cat > "$STUB_BIN/multica" <<'EOF'
#!/usr/bin/env bash
if [[ "${1:-}" == runtime && "${2:-}" == list ]]; then
  cat "$TEST_RUNTIME_JSON_FILE"
  exit 0
fi
exit 0
EOF
cat > "$STUB_BIN/ssh" <<'EOF'
#!/usr/bin/env bash
printf 'ssh %s\n' "$*" >> "$STUB_LOG"
host=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -n) shift ;;
    -o) shift 2 ;;
    *) if [[ -z "$host" ]]; then host="$1"; fi; shift ;;
  esac
done
if [[ "$host" == multica@* ]]; then printf '{"port":29996,"token":"tok-flip"}\n'; exit 0; fi
cat > "$STUB_STATE/remote-$host.sh"
if grep -q '^MODE=probe' "$STUB_STATE/remote-$host.sh"; then
  if [[ "${TEST_PROBE_FAIL_HOST:-}" == "$host" ]]; then exit 1; fi
  printf 'version=old port=29999 active=0 cli=old writable=yes\n'
  exit 0
fi
if [[ "${TEST_FAIL_HOST:-}" == "$host" ]]; then exit 1; fi
printf '[remote] rollout complete: version=%s\n' "$TEST_TAG"
EOF
cat > "$STUB_BIN/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  *"start multica-daemon-dsh@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-dsh@\([0-9]*\)\.service.*/\1/p')"
    port=$((29996 + gen))
    mkdir -p "$DSH_RUNTIME_ROOT/gens/$gen"
    printf '{"port":%s,"token":"tok-gen%s","instance_id":"inst-%s","daemon_id":"did","generation":"%s"}\n' \
      "$port" "$gen" "$gen" "$gen" > "$DSH_RUNTIME_ROOT/gens/$gen/daemon-drain.json"
    : > "$STUB_STATE/gen${gen}_active"; exit 0 ;;
  *"stop multica-daemon-dsh@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-dsh@\([0-9]*\)\.service.*/\1/p')"
    rm -f "$STUB_STATE/gen${gen}_active"; exit 0 ;;
  *"is-active multica-daemon-dsh@1.service"*)
    if [[ -e "$STUB_STATE/retired1" ]]; then echo inactive; exit 3; fi
    if [[ -e "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-dsh@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-dsh@\([0-9]*\)\.service.*/\1/p')"
    if [[ -e "$STUB_STATE/retired${gen}" ]]; then echo inactive; exit 3; fi
    if [[ -e "$STUB_STATE/gen${gen}_active" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active"*) echo inactive; exit 3 ;;
  *"restart multica-daemon.service"*) : > "$STUB_STATE/restarted_ddv"; exit 0 ;;
  *"restart multica-daemon"*) : > "$STUB_STATE/restarted"; exit 0 ;;
  *) exit 0 ;;
esac
EOF
cat > "$STUB_BIN/sudo" <<'EOF'
#!/usr/bin/env bash
printf 'sudo %s\n' "$*" >> "$STUB_LOG"
case "$*" in *"sv -w 60 restart multica") : > "$STUB_STATE/restarted" ;; esac
EOF
cat > "$STUB_BIN/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >> "$STUB_LOG"
url="${@: -1}"
case "$url" in
  http://127.0.0.1:29990/health)
    if [[ -e "$STUB_STATE/restarted_ddv" ]]; then cli="$TEST_TAG"; else cli="${TEST_DDV_CLI:-old-cli}"; fi
    printf '{"status":"running","active_task_count":%s,"cli_version":"%s"}\n' "${TEST_DDV_ACTIVE:-0}" "$cli"; exit 0 ;;
  http://127.0.0.1:29990/drain/begin) printf '{"token":"ddv-lease","status":"draining"}\n'; exit 0 ;;
  http://127.0.0.1:29990/drain/status)
    if [[ "${TEST_DRAIN_TIMEOUT:-0}" == 1 ]]; then printf '{"status":"draining"}\n'; else printf '{"status":"drained"}\n'; fi
    exit 0 ;;
  http://127.0.0.1:29997/drain/retire)
    [[ "$*" == *"Authorization: Bearer tok-gen1"* ]] || exit 9
    : > "$STUB_STATE/retired1"; printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:29998/drain/retire)
    [[ "$*" == *"Authorization: Bearer tok-gen2"* ]] || exit 9
    : > "$STUB_STATE/retired2"; rm -f "$STUB_STATE/gen2_active"; printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:29995/health)
    if [[ -e "$STUB_STATE/restarted" ]]; then cli="$TEST_TAG"; else cli=old-cli; fi
    printf '{"status":"running","active_task_count":0,"cli_version":"%s"}\n' "$cli"; exit 0 ;;
  http://127.0.0.1:29995/drain/begin) printf '{"token":"mi-lease","status":"draining"}\n'; exit 0 ;;
  http://127.0.0.1:29995/drain/status)
    if [[ "${TEST_DRAIN_TIMEOUT:-0}" == 1 ]]; then printf '{"status":"draining"}\n'; else printf '{"status":"drained"}\n'; fi
    exit 0 ;;
  http://127.0.0.1:29996/health)
    if [[ -e "$STUB_STATE/flip_retired" ]]; then cli="$TEST_TAG"; else cli=old-cli; fi
    printf '{"status":"running","active_task_count":0,"cli_version":"%s"}\n' "$cli"; exit 0 ;;
  http://127.0.0.1:29996/drain/retire)
    [[ "$*" == *"Authorization: Bearer tok-flip"* ]] || exit 9
    if [[ "${TEST_RETIRE_FAIL:-0}" == 1 ]]; then printf '{"error":"nope"}\n500'; exit 0; fi
    : > "$STUB_STATE/flip_retired"; printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:*/drain/retire)
    port="${url#http://127.0.0.1:}"; port="${port%/drain/retire}"
    gen=$((port - 29996))
    [[ "$*" == *"Authorization: Bearer tok-gen${gen}"* ]] || exit 9
    : > "$STUB_STATE/retired${gen}"; rm -f "$STUB_STATE/gen${gen}_active"
    printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:29997/health|http://127.0.0.1:29998/health|http://127.0.0.1:29999/health)
    printf '{"status":"running"}\n'; exit 0 ;;
  http://127.0.0.1:1/health) exit 7 ;;
  http://127.0.0.1:*/health)
    printf '{"status":"running"}\n'; exit 0 ;;
  *) printf 'unexpected-url:%s\n' "$url" >> "$STUB_LOG"; exit 9 ;;
esac
EOF
chmod +x "$STUB_BIN"/*
export PATH="$STUB_BIN:$PATH"
export SYSTEMCTL_BIN="$STUB_BIN/systemctl" CURL_BIN="$STUB_BIN/curl"

write_runtime_json() { # $1 = cli_version for all online runtimes
  TEST_RUNTIME_JSON_FILE="$SANDBOX/runtimes.json"
  cat > "$TEST_RUNTIME_JSON_FILE" <<EOF
[
 {"name":"Claude (ddv-server)","custom_name":"00-ddv-server","status":"online","metadata":{"cli_version":"$1"}},
 {"name":"Claude (mi12s)","custom_name":"02-xiaomi12s-server","status":"online","metadata":{"cli_version":"$1"}},
 {"name":"Claude (flip5)","custom_name":"03-flip5-server","status":"online","metadata":{"cli_version":"$1"}},
 {"name":"Old (flip5)","custom_name":"03-flip5-server","status":"offline","metadata":{"cli_version":"v0.15.0-old"}}
]
EOF
  export TEST_RUNTIME_JSON_FILE
}

# --- Scenario 1: invalid args fail closed before any host mutation --------
for bad in \
  "" \
  "deadbeef" \
  "$TEST_SHA 2" \
  "$TEST_SHA 1 bogus-host" \
  "$TEST_SHA 1 all --bogus"; do
  # shellcheck disable=SC2086
  if "$SCRIPT" $bad > "$SANDBOX/bad.out" 2>&1; then
    fail "invalid args accepted: $bad"
  fi
done
[[ ! -e "$STUB_LOG" ]] || fail "invalid args ran commands"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "invalid args created gens/2"
grep -q '0.0.0-old' "$HOME_DIR/.local/bin/multica" || fail "invalid args changed local binary"

# --- Scenario 2: dry_run=1 probes all hosts and mutates nothing -----------
write_runtime_json old-cli
"$SCRIPT" "$TEST_SHA" > "$SANDBOX/dry.out" 2>&1 || { cat "$SANDBOX/dry.out"; fail "dry run exited non-zero"; }
assert_contains "$SANDBOX/dry.out" "dry run: nothing changed"
assert_contains "$SANDBOX/dry.out" "ddv-server: main version=0.0.0-old"
assert_contains "$SANDBOX/dry.out" "mi12s-server-02: version=old"
assert_contains "$SANDBOX/dry.out" "flip5-server-03: version=old"
assert_contains "$STUB_LOG" "git fetch -q origin multica-moct"
assert_contains "$STUB_LOG" "gh run list --repo ddvnguyen/multica-x --workflow CI"
assert_contains "$STUB_LOG" "node scripts/mmx-version.mjs --commit $TEST_SHA"
assert_contains "$STUB_LOG" "ssh -o BatchMode=yes mi12s-server-02"
assert_contains "$STUB_LOG" "ssh -o BatchMode=yes flip5-server-03"
assert_not_contains "$STUB_LOG" "go build"
assert_not_contains "$STUB_LOG" "scp "
assert_not_contains "$STUB_LOG" "restart multica-daemon"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dry run created gens/2"
[[ ! -e "$STUB_STATE/restarted_ddv" ]] || fail "dry run restarted the main daemon"
grep -q '0.0.0-old' "$HOME_DIR/.local/bin/multica" || fail "dry run swapped the local binary"
[[ ! -e "$HOME_DIR/.local/bin/multica.bak" ]] || fail "dry run created a .bak"
grep -q '^MODE=probe' "$STUB_STATE/remote-mi12s-server-02.sh" || fail "mi12s probe script missing"

# --- Scenario 3: dry_run=0 rolls out all hosts ----------------------------
: > "$STUB_LOG"
write_runtime_json "$TEST_TAG"
"$SCRIPT" "$TEST_SHA" 0 all > "$SANDBOX/rollout.out" 2>&1 || { cat "$SANDBOX/rollout.out"; fail "rollout exited non-zero"; }
assert_contains "$SANDBOX/rollout.out" "done: $TEST_TAG rolled out to ddv-server,mi12s-server-02,flip5-server-03"
assert_contains "$SANDBOX/rollout.out" "runtime verify OK: 1 online runtime(s) on ddv-server"
assert_contains "$SANDBOX/rollout.out" "runtime verify OK: 1 online runtime(s) on mi12s-server-02"
assert_contains "$SANDBOX/rollout.out" "runtime verify OK: 1 online runtime(s) on flip5-server-03"

# Built once per arch with exact Dockerfile-style ldflags.
assert_contains "$STUB_LOG" "go build GOARCH=amd64"
assert_contains "$STUB_LOG" "go build GOARCH=arm64"
[[ "$(grep -c 'go build GOARCH=amd64' "$STUB_LOG")" -eq 1 ]] || fail "amd64 not built exactly once"
[[ "$(grep -c 'go build GOARCH=arm64' "$STUB_LOG")" -eq 1 ]] || fail "arm64 not built exactly once"
assert_contains "$STUB_LOG" "-X main.version=$TEST_TAG -X main.commit=$TEST_SHA -X main.date="
# Builds come from a detached worktree at $SHA, not the checkout tip.
assert_contains "$STUB_LOG" "git worktree add -q --detach $SANDBOX/tmp/daemons-src $TEST_SHA"
assert_contains "$STUB_LOG" "go build GOARCH=amd64 cwd=$SANDBOX/tmp/daemons-src/server"
assert_contains "$STUB_LOG" "go build GOARCH=arm64 cwd=$SANDBOX/tmp/daemons-src/server"

# ddv-server: dsh gen2 rolled out with inherited env, main binary swapped.
[[ -d "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dsh gen2 not staged"
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "CUSTOM_INHERITED=keep-me"
# Deploy shell exports must not leak; predecessor TMPDIR/PATH win.
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "TMPDIR=/old/tmp"
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "PATH=/old/bin:/usr/bin"
assert_not_contains "$DSH_RUNTIME_ROOT/gens/2/env" "TMPDIR=$SANDBOX/tmp"
assert_not_contains "$DSH_RUNTIME_ROOT/gens/2/env" "$STUB_BIN"
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_GENERATION=2"
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-1"
assert_contains "$STUB_LOG" "29997/drain/retire"
assert_contains "$STUB_LOG" "systemctl --user restart multica-daemon.service"
[[ -e "$STUB_STATE/restarted_ddv" ]] || fail "main daemon was not restarted"
grep -q 'multica 0.0.0-old' "$HOME_DIR/.local/bin/multica.bak" || fail "local .bak missing old binary"
grep -q "$TEST_TAG" "$HOME_DIR/.local/bin/multica" || fail "local binary not swapped to $TEST_TAG"
[[ ! -e "$HOME_DIR/.local/bin/multica.new" ]] || fail "local .new left behind"

# Remote hosts: arm64 staged at <bin>.new, then rolled out.
assert_contains "$STUB_LOG" "scp -q $SANDBOX/tmp/bin/linux-arm64/multica mi12s-server-02:$REMOTE_BIN.new"
assert_contains "$STUB_LOG" "scp -q $SANDBOX/tmp/bin/linux-arm64/multica flip5-server-03:$REMOTE_BIN.new"
assert_contains "$STUB_LOG" "ssh -o BatchMode=yes mi12s-server-02"
assert_contains "$STUB_LOG" "ssh -o BatchMode=yes flip5-server-03"
mi_script="$STUB_STATE/remote-mi12s-server-02.sh"
flip_script="$STUB_STATE/remote-flip5-server-03.sh"
assert_contains "$mi_script" "MODE=rollout-systemd"
assert_contains "$mi_script" "RESTART_CMD=sudo\ -n\ sv\ -w\ 60\ restart\ multica"
assert_contains "$mi_script" "FORCE=0"
assert_contains "$flip_script" "MODE=rollout-runit"
assert_contains "$flip_script" "PRIV=sudo\\ -n\\ -u\\ multica"
assert_contains "$flip_script" "RESTART_CMD=sv\\ restart\\ multica"
# Phone hosts have no jq: remote scripts must not call it.
assert_not_contains "$mi_script" "jq"
assert_not_contains "$flip_script" "jq"
cp "$mi_script" "$SANDBOX/mi-normal.sh"
cp "$flip_script" "$SANDBOX/flip-normal.sh"

# --- Scenario 4: execute the generated remote scripts locally -------------
# mi12s: drain begin/status wait, swap keeping .bak, restart, health == TAG.
rm -rf "$SANDBOX/remote"; mkdir -p "$SANDBOX/remote"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
printf '#!/usr/bin/env bash\necho "multica %s (commit: %s, built: test)"\n' "$TEST_TAG" "$TEST_SHA" > "$REMOTE_BIN.new"
chmod +x "$REMOTE_BIN" "$REMOTE_BIN.new"
: > "$STUB_LOG"
rm -f "$STUB_STATE/restarted"
env -i PATH="$PATH" HOME="$SANDBOX/mi-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
  TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" \
  bash "$SANDBOX/mi-normal.sh" > "$SANDBOX/mi-run.out" 2>&1 || { cat "$SANDBOX/mi-run.out"; fail "mi12s remote script failed"; }
assert_contains "$SANDBOX/mi-run.out" "drained"
assert_contains "$SANDBOX/mi-run.out" "swapped $REMOTE_BIN (backup $REMOTE_BIN.bak)"
assert_contains "$SANDBOX/mi-run.out" "healthy cli_version=$TEST_TAG"
assert_contains "$SANDBOX/mi-run.out" "rollout complete: version=$TEST_TAG"
assert_contains "$STUB_LOG" "29995/drain/begin"
assert_contains "$STUB_LOG" "sudo -n sv -w 60 restart multica"
grep -q '0.0.0-old' "$REMOTE_BIN.bak" || fail "mi12s .bak missing old binary"
grep -q "$TEST_TAG" "$REMOTE_BIN" || fail "mi12s binary not swapped"
[[ ! -e "$REMOTE_BIN.new" ]] || fail "mi12s .new left behind"

# A stale drain file in $HOME must lose to the live profile file.
grep -q '^DRAIN_JSON=.*tok-flip' "$flip_script" || fail "flip5 drain file not passed inline"
assert_contains "$SANDBOX/mi-normal.sh" "DRAIN_JSON=''"
mkdir -p "$SANDBOX/stale-home/.multica/profiles/z"
printf '{"port":1,"token":"stale"}\n' > "$SANDBOX/stale-home/.multica/daemon-drain.json"
cp "$SANDBOX/mi-home/.multica/daemon-drain.json" "$SANDBOX/stale-home/.multica/profiles/z/daemon-drain.json"
probe_script="$SANDBOX/mi-probe.sh"
sed 's/^MODE=.*/MODE=probe/' "$SANDBOX/mi-normal.sh" > "$probe_script"
env -i PATH="$PATH" HOME="$SANDBOX/stale-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
  TEST_TAG="$TEST_TAG" bash "$probe_script" > "$SANDBOX/stale.out" 2>&1 || { cat "$SANDBOX/stale.out"; fail "stale-drain probe failed"; }
assert_contains "$SANDBOX/stale.out" "port=29995"

# flip5: swap as ddv, then /drain/retire (no jq, drain file read via priv
# fallback when unreadable; readable here so the local test needs no sudo).
rm -rf "$SANDBOX/remote"; mkdir -p "$SANDBOX/remote"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
printf '#!/usr/bin/env bash\necho "multica %s (commit: %s, built: test)"\n' "$TEST_TAG" "$TEST_SHA" > "$REMOTE_BIN.new"
chmod +x "$REMOTE_BIN" "$REMOTE_BIN.new"
: > "$STUB_LOG"
rm -f "$STUB_STATE/flip_retired"
env -i PATH="$PATH" HOME="$SANDBOX/flip-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
  TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" \
  bash "$SANDBOX/flip-normal.sh" > "$SANDBOX/flip-run.out" 2>&1 || { cat "$SANDBOX/flip-run.out"; fail "flip5 remote script failed"; }
assert_contains "$SANDBOX/flip-run.out" "swapped $REMOTE_BIN (backup $REMOTE_BIN.bak)"
assert_contains "$SANDBOX/flip-run.out" "retire accepted"
assert_contains "$SANDBOX/flip-run.out" "healthy cli_version=$TEST_TAG"
assert_contains "$STUB_LOG" "29996/drain/retire"
assert_contains "$STUB_LOG" "Authorization: Bearer tok-flip"
grep -q '0.0.0-old' "$REMOTE_BIN.bak" || fail "flip5 .bak missing old binary"
grep -q "$TEST_TAG" "$REMOTE_BIN" || fail "flip5 binary not swapped"

# --- Scenario 5: host subset builds only the needed arch ------------------
: > "$STUB_LOG"
"$SCRIPT" "$TEST_SHA" 0 flip5-server-03 > "$SANDBOX/subset.out" 2>&1 || { cat "$SANDBOX/subset.out"; fail "flip5-only rollout exited non-zero"; }
assert_contains "$STUB_LOG" "go build GOARCH=arm64"
assert_not_contains "$STUB_LOG" "go build GOARCH=amd64"
assert_contains "$STUB_LOG" "scp -q $SANDBOX/tmp/bin/linux-arm64/multica flip5-server-03:"
assert_not_contains "$STUB_LOG" "mi12s-server-02"
assert_not_contains "$STUB_LOG" "systemctl --user restart multica-daemon.service"
assert_not_contains "$SANDBOX/subset.out" "runtime verify OK: 1 online runtime(s) on ddv-server"

# --- Scenario 6: --force skips drain wait and uses privileged restart -----
: > "$STUB_LOG"
"$SCRIPT" "$TEST_SHA" 0 flip5-server-03 --force > "$SANDBOX/force-flip.out" 2>&1 || { cat "$SANDBOX/force-flip.out"; fail "flip5 force rollout exited non-zero"; }
force_flip="$STUB_STATE/remote-flip5-server-03.sh"
assert_contains "$force_flip" "FORCE=1"
assert_contains "$force_flip" "RESTART_CMD=sudo\\ -n\\ -u\\ multica\\ sv\\ restart\\ multica"

: > "$STUB_LOG"
rm -f "$STUB_STATE/restarted_ddv"
"$SCRIPT" "$TEST_SHA" 0 ddv-server --force > "$SANDBOX/force-ddv.out" 2>&1 || { cat "$SANDBOX/force-ddv.out"; fail "ddv force rollout exited non-zero"; }
assert_contains "$SANDBOX/force-ddv.out" "ddv-server main: force, skipping drain wait"
assert_not_contains "$STUB_LOG" "29990/drain/begin"
assert_contains "$STUB_LOG" "systemctl --user restart multica-daemon.service"

# --- Scenario 7: drain timeout without --force fails before swapping ------
rm -rf "$SANDBOX/remote"; mkdir -p "$SANDBOX/remote"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
printf '#!/usr/bin/env bash\necho "multica %s (commit: %s, built: test)"\n' "$TEST_TAG" "$TEST_SHA" > "$REMOTE_BIN.new"
chmod +x "$REMOTE_BIN" "$REMOTE_BIN.new"
: > "$STUB_LOG"
rm -f "$STUB_STATE/restarted"
sed 's/^DRAIN_SECONDS=.*/DRAIN_SECONDS=1/' "$SANDBOX/mi-normal.sh" > "$SANDBOX/mi-timeout.sh"
if TEST_DRAIN_TIMEOUT=1 env -i PATH="$PATH" HOME="$SANDBOX/mi-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
    TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" TEST_DRAIN_TIMEOUT=1 \
    bash "$SANDBOX/mi-timeout.sh" > "$SANDBOX/mi-timeout.out" 2>&1; then
  fail "drain timeout did not fail the rollout"
fi
assert_contains "$SANDBOX/mi-timeout.out" "drain timed out"
grep -q '0.0.0-old' "$REMOTE_BIN" || fail "binary was swapped despite drain timeout"
[[ -e "$REMOTE_BIN.new" ]] || fail "staged .new was consumed despite drain timeout"

# --- Scenario 8: runtime heartbeat mismatch fails the rollout -------------
write_runtime_json old-cli
if "$SCRIPT" "$TEST_SHA" 0 flip5-server-03 > "$SANDBOX/verify-fail.out" 2>&1; then
  fail "rollout passed despite stale runtime cli_version"
fi
assert_contains "$SANDBOX/verify-fail.out" "runtime verify FAIL"
assert_contains "$SANDBOX/verify-fail.out" "03-flip5-server"
assert_contains "$SANDBOX/verify-fail.out" "old-cli"

# --- Scenario 8b: dry run fails when a host probe cannot be reached ------
if TEST_PROBE_FAIL_HOST=mi12s-server-02 "$SCRIPT" "$TEST_SHA" > "$SANDBOX/probe-fail.out" 2>&1; then
  fail "dry run passed despite an unreachable host"
fi
assert_contains "$SANDBOX/probe-fail.out" "mi12s-server-02: probe failed"

# --- Scenario 8c: missing drain credential fails closed before swap ------
rm -rf "$SANDBOX/remote"; mkdir -p "$SANDBOX/remote" "$SANDBOX/nodrain-home"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
printf '#!/usr/bin/env bash\necho "multica %s (commit: %s, built: test)"\n' "$TEST_TAG" "$TEST_SHA" > "$REMOTE_BIN.new"
chmod +x "$REMOTE_BIN" "$REMOTE_BIN.new"
: > "$STUB_LOG"
if env -i PATH="$PATH" HOME="$SANDBOX/nodrain-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
    TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" \
    bash "$SANDBOX/mi-normal.sh" > "$SANDBOX/mi-nodrain.out" 2>&1; then
  fail "mi12s restarted without a drain credential"
fi
assert_contains "$SANDBOX/mi-nodrain.out" "refusing to restart without drain"
grep -q '0.0.0-old' "$REMOTE_BIN" || fail "mi12s binary was swapped without a drain credential"
assert_not_contains "$STUB_LOG" "restart multica-daemon"

: > "$STUB_LOG"
sed "s/^DRAIN_JSON=.*/DRAIN_JSON=''/" "$SANDBOX/flip-normal.sh" > "$SANDBOX/flip-empty.sh"
if env -i PATH="$PATH" HOME="$SANDBOX/nodrain-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
    TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" \
    bash "$SANDBOX/flip-empty.sh" > "$SANDBOX/flip-nodrain.out" 2>&1; then
  fail "flip5 restarted without a drain credential"
fi
assert_contains "$SANDBOX/flip-nodrain.out" "refusing to swap/restart without drain"
grep -q '0.0.0-old' "$REMOTE_BIN" || fail "flip5 binary was swapped without a drain credential"
assert_not_contains "$STUB_LOG" "drain/retire"

# --- Scenario 8d: non-200 /drain/retire fails and restores the binary -----
: > "$STUB_LOG"
rm -f "$STUB_STATE/flip_retired"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$REMOTE_BIN"
printf '#!/usr/bin/env bash\necho "multica %s (commit: %s, built: test)"\n' "$TEST_TAG" "$TEST_SHA" > "$REMOTE_BIN.new"
chmod +x "$REMOTE_BIN" "$REMOTE_BIN.new"
if TEST_RETIRE_FAIL=1 env -i PATH="$PATH" HOME="$SANDBOX/flip-home" STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" \
    TEST_TAG="$TEST_TAG" TEST_SHA="$TEST_SHA" TEST_RETIRE_FAIL=1 \
    bash "$SANDBOX/flip-normal.sh" > "$SANDBOX/flip-retire-fail.out" 2>&1; then
  fail "flip5 succeeded despite /drain/retire returning 500"
fi
assert_contains "$SANDBOX/flip-retire-fail.out" "HTTP 500"
assert_contains "$SANDBOX/flip-retire-fail.out" "restored previous binary"
grep -q '0.0.0-old' "$REMOTE_BIN" || fail "flip5 binary not restored after retire failure"
assert_not_contains "$STUB_LOG" "sv restart"

# --- Scenario 8e: ddv main without drain credential fails before swap -----
: > "$STUB_LOG"
rm -f "$STUB_STATE/restarted_ddv"
printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$HOME_DIR/.local/bin/multica"
if MULTICA_DDV_DRAIN_FILE="$SANDBOX/nodrain.json" "$SCRIPT" "$TEST_SHA" 0 ddv-server \
    > "$SANDBOX/ddv-nodrain.out" 2>&1; then
  fail "ddv main restarted without a drain credential"
fi
assert_contains "$SANDBOX/ddv-nodrain.out" "ddv-server main: no drain credential"
grep -q '0.0.0-old' "$HOME_DIR/.local/bin/multica" || fail "ddv main binary swapped without drain"
assert_not_contains "$STUB_LOG" "restart multica-daemon.service"

# --- Scenario 9: SHA not on multica-moct fails closed ---------------------
: > "$STUB_LOG"
if TEST_NOT_ANCESTOR=1 "$SCRIPT" "$TEST_SHA" 0 all > "$SANDBOX/ancestor.out" 2>&1; then
  fail "rollout passed for a SHA not on multica-moct"
fi
assert_contains "$SANDBOX/ancestor.out" "is not on multica-moct"
assert_not_contains "$STUB_LOG" "go build"
assert_not_contains "$STUB_LOG" "scp "

# --- Scenario 10: deploy-server01.sh honors SKIP_LOCAL_DAEMON_UPDATE ------
assert_contains "$REPO_ROOT/scripts/deploy-server01.sh" "SKIP_LOCAL_DAEMON_UPDATE"
assert_contains "$REPO_ROOT/docs/deploy-main.md" "multica-daemon-rollout"
assert_contains "$REPO_ROOT/docs/deploy-main.md" "SKIP_LOCAL_DAEMON_UPDATE=1"
assert_not_contains "$REPO_ROOT/docs/deploy-main.md" "Daemons on other"

printf 'komodo-deploy-daemons.test.sh: PASS\n'
