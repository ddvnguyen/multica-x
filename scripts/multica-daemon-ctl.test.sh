#!/usr/bin/env bash
# multica-daemon-ctl tests (M-1310): covers main flavor (systemd),
# MULTICA_DAEMON_EXCLUDE_PROVIDERS / MULTICA_DAEMON_PROVIDERS inheritance
# across rollouts, runit legacy retire (sv once before POST, sv up on
# failure), runit gen retire (sentinel before POST, finish self-cleanup
# with real runsv/sv asserting NO restart after retire).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/multica-daemon-ctl.sh"
SANDBOX="$(mktemp -d "$REPO_ROOT/.multica-daemon-ctl-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
assert_contains() { grep -qF -- "$2" "$1" || fail "expected '$2' in $1"; }
assert_not_contains() { ! grep -qF -- "$2" "$1" || fail "did not expect '$2' in $1"; }
line_of() { grep -nF -- "$2" "$1" | head -n 1 | cut -d: -f1; }

mkdir -p "$SANDBOX/bin" "$SANDBOX/home/.multica"
printf '{"token":"mul_fake"}\n' > "$SANDBOX/home/.multica/config.json"
printf 'machine-daemon-id-1\n' > "$SANDBOX/home/.multica/daemon.id"
printf '#!/bin/sh\necho fake-multica\n' > "$SANDBOX/multica-bin"
chmod +x "$SANDBOX/multica-bin"

# --- systemd stubs for main flavor -----------------------------------------
cat > "$SANDBOX/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  *daemon-reload*|*enable*|*disable*|*restart*) exit 0 ;;
  *"show -p MainPID"*) echo 0; exit 0 ;;
  *"show -p Environment"*) echo "MULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces"; exit 0 ;;
  *"start multica-daemon-gen@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-gen@\([0-9]*\)\.service.*/\1/p')"
    port=$((30000 + gen))
    mkdir -p "$MAIN_RUNTIME_ROOT/gens/$gen"
    printf '{"port":%s,"token":"tok-main-%s","instance_id":"main-inst-%s","daemon_id":"machine-daemon-id-1","generation":"%s"}\n' \
      "$port" "$gen" "$gen" "$gen" > "$MAIN_RUNTIME_ROOT/gens/$gen/daemon-drain.json"
    : > "$STUB_STATE/main_gen${gen}_active"
    exit 0 ;;
  *"stop multica-daemon-gen@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-gen@\([0-9]*\)\.service.*/\1/p')"
    rm -f "$STUB_STATE/main_gen${gen}_active"
    exit 0 ;;
  *"is-active multica-daemon.service"*)
    if [[ -e "$STUB_STATE/legacy_active" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-gen@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-gen@\([0-9]*\)\.service.*/\1/p')"
    [[ -e "$STUB_STATE/main_gen${gen}_active" ]] && { echo active; exit 0; }
    echo inactive; exit 3 ;;
  *is-active*) echo inactive; exit 3 ;;
  *) exit 0 ;;
esac
EOF

cat > "$SANDBOX/bin/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >> "$STUB_LOG"
url="${@: -1}"
case "$url" in
  */health) printf '{"status":"running"}\n'; exit 0 ;;
  */drain/retire)
    if [[ -e "$STUB_STATE/retire_fail_500" ]]; then
      printf '{"error":"boom"}\n500'
      exit 0
    fi
    case "$url" in
      *30000/drain/retire*)
        rm -f "$STUB_STATE/legacy_active" ;;
      *30001/drain/retire*)
        [[ -f "$MAIN_RUNTIME_ROOT/gens/1/retired" ]] || printf 'missing-sentinel-before-post:1\n' >> "$STUB_LOG"
        rm -f "$STUB_STATE/main_gen1_active"
        if [[ -n "${RUNIT_SVDIR:-}" && -f "$MAIN_RUNTIME_ROOT/gens/1/sv/finish" ]]; then
          printf 'gen1_finish_seen_retired=yes\n' >> "$STUB_LOG"
        fi ;;
      *30002/drain/retire*)
        [[ -f "$MAIN_RUNTIME_ROOT/gens/2/retired" ]] || printf 'missing-sentinel-before-post:2\n' >> "$STUB_LOG"
        rm -f "$STUB_STATE/main_gen2_active" ;;
    esac
    printf '{"status":"draining"}\n200'
    exit 0 ;;
  *) printf 'unexpected-url:%s\n' "$url" >> "$STUB_LOG"; exit 9 ;;
esac
EOF

cat > "$SANDBOX/bin/sv-stub" <<'EOF'
#!/usr/bin/env bash
printf 'sv %s\n' "$*" >> "$STUB_LOG"
cmd="${1:-}"
target="${2:-}"
case "$cmd" in
  status)
    [[ -e "$STUB_STATE/sv_status_denied" ]] && { echo "fail: $target: unable to open supervise/ok: access denied" >&2; exit 1; }
    if [[ -e "$STUB_STATE/legacy_active" ]]; then echo "run: $target: (pid 123) 10s"; exit 0; fi
    echo "down: $target: 0s"; exit 0 ;;
  once)
    [[ -e "$STUB_STATE/sv_denied" ]] && { echo "fail: $target: unable to open supervise/ok: access denied" >&2; exit 1; }
    [[ "$target" == /* ]] || { printf 'bare-sv-target:%s\n' "$target" >> "$STUB_LOG"; exit 1; }
    exit 0 ;;
  up|down|exit|start)
    [[ "$target" == /* || "$target" == "." ]] || { printf 'bare-sv-target:%s\n' "$target" >> "$STUB_LOG"; exit 1; }
    exit 0 ;;
  *) exit 0 ;;
esac
EOF
cat > "$SANDBOX/bin/pgrep-stub" <<'EOF'
#!/usr/bin/env bash
if [[ -e "$STUB_STATE/unsupervised_svdir" ]]; then exit 1; fi
if [[ "${1:-}" == "-af" ]]; then
  printf '999 runsvdir -P %s\n' "${RUNIT_SVDIR:-}"
  exit 0
fi
exit 1
EOF
chmod +x "$SANDBOX/bin/systemctl" "$SANDBOX/bin/curl" "$SANDBOX/bin/sv-stub" "$SANDBOX/bin/pgrep-stub"
export PGREP_BIN="$SANDBOX/bin/pgrep-stub"

# --- Scenario 1: systemd main flavor + exclude/providers inheritance -------
export HOME="$SANDBOX/home"
export SYSTEMCTL_BIN="$SANDBOX/bin/systemctl"
export CURL_BIN="$SANDBOX/bin/curl"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user"
export MAIN_RUNTIME_ROOT="$SANDBOX/main-rt"
export STUB_STATE="$SANDBOX/state1"
export STUB_LOG="$SANDBOX/calls1.log"
mkdir -p "$STUB_STATE" "$SYSTEMD_USER_DIR"
: > "$STUB_STATE/legacy_active"
: > "$STUB_LOG"
printf '{"port":30000,"token":"tok-leg","instance_id":"leg-inst","daemon_id":"machine-daemon-id-1"}\n' \
  > "$SANDBOX/home/.multica/daemon-drain.json"

"$SCRIPT" --flavor main --backend systemd \
  --exclude-providers dsh --providers claude,codex \
  --legacy-drain-file "$SANDBOX/home/.multica/daemon-drain.json" \
  rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/s1g1.out" 2>&1 || { cat "$SANDBOX/s1g1.out"; fail "main gen 1 rollout failed"; }

assert_contains "$MAIN_RUNTIME_ROOT/gens/1/env" "MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh"
assert_contains "$MAIN_RUNTIME_ROOT/gens/1/env" "MULTICA_DAEMON_PROVIDERS=claude,codex"
assert_contains "$STUB_LOG" "30000/drain/retire"
assert_contains "$STUB_LOG" "systemctl --user disable multica-daemon.service"

# Roll gen 2 with NO --exclude-providers or --providers flags: both MUST be inherited.
"$SCRIPT" --flavor main --backend systemd \
  rollout 2 --binary "$SANDBOX/multica-bin" --sha sha2 --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/s1g2.out" 2>&1 || { cat "$SANDBOX/s1g2.out"; fail "main gen 2 rollout failed"; }

assert_contains "$MAIN_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh"
assert_contains "$MAIN_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_PROVIDERS=claude,codex"
assert_contains "$MAIN_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=main-inst-1"

# Roll gen 3 with explicit --exclude-providers override: new value wins.
"$SCRIPT" --flavor main --backend systemd \
  --exclude-providers dsh,gemini \
  rollout 3 --binary "$SANDBOX/multica-bin" --sha sha3 --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/s1g3.out" 2>&1 || { cat "$SANDBOX/s1g3.out"; fail "main gen 3 rollout failed"; }

assert_contains "$MAIN_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh,gemini"
if grep -qxF "MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh" "$MAIN_RUNTIME_ROOT/gens/3/env"; then
  fail "did not expect exact line MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh in gens/3/env"
fi
assert_contains "$MAIN_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PROVIDERS=claude,codex"
assert_contains "$MAIN_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_PEERS=main-inst-2@127.0.0.1:30002"

# --- Scenario 2: runit legacy retire uses sv once before POST & sv up on fail ---
export MAIN_RUNTIME_ROOT="$SANDBOX/runit-rt2"
export RUNIT_SVDIR="$SANDBOX/svdir2"
export SV_CMD="$SANDBOX/bin/sv-stub"
export STUB_STATE="$SANDBOX/state2"
export STUB_LOG="$SANDBOX/calls2.log"
mkdir -p "$STUB_STATE" "$RUNIT_SVDIR/multica/supervise"
: > "$RUNIT_SVDIR/multica/supervise/control"
: > "$STUB_STATE/legacy_active"
: > "$STUB_STATE/retire_fail_500"
: > "$STUB_LOG"

# Verify sv once before POST and sv up undo when retire returns HTTP 500.
export LEGACY_DRAIN_JSON='{"port":30000,"token":"tok-leg","instance_id":"leg-inst","daemon_id":"machine-daemon-id-1"}'
# Pre-create gen 1 fixture so wait_for_health succeeds immediately without real runsv.
mkdir -p "$MAIN_RUNTIME_ROOT/gens/1"
printf '{"port":30001,"token":"tok-main-1","instance_id":"main-inst-1","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json"

if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --sv-cmd "$SV_CMD" \
    --runit-legacy-service multica \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s2fail.out" 2>&1; then
  fail "runit legacy retire should have failed on HTTP 500"
fi
once_line="$(line_of "$STUB_LOG" "sv once $RUNIT_SVDIR/multica")"
post_line="$(line_of "$STUB_LOG" "30000/drain/retire")"
up_line="$(line_of "$STUB_LOG" "sv up $RUNIT_SVDIR/multica")"
[[ -n "$once_line" && -n "$post_line" && -n "$up_line" ]] \
  || fail "missing sv once/POST/sv up in $STUB_LOG (once=$once_line post=$post_line up=$up_line)"
(( once_line < post_line && post_line < up_line )) \
  || fail "wrong order: once($once_line) < post($post_line) < up($up_line) required"
assert_not_contains "$STUB_LOG" "bare-sv-target"

# --- Scenario 3: runit gen retire writes sentinel before POST, cleans up ---
export MAIN_RUNTIME_ROOT="$SANDBOX/runit-rt3"
export RUNIT_SVDIR="$SANDBOX/svdir3"
export STUB_STATE="$SANDBOX/state3"
export STUB_LOG="$SANDBOX/calls3.log"
mkdir -p "$STUB_STATE" "$RUNIT_SVDIR/multica-gen-1" "$MAIN_RUNTIME_ROOT/gens/1" "$MAIN_RUNTIME_ROOT/gens/2"
: > "$STUB_LOG"
printf '{"port":30001,"token":"tok-gen1","instance_id":"r-inst-1","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf '{"port":30002,"token":"tok-gen2","instance_id":"r-inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/2/daemon-drain.json"

# Simulate failure on gen 1 retire -> sentinel must be removed & sv up called.
: > "$STUB_STATE/retire_fail_500"
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --sv-cmd "$SV_CMD" \
    rollout 2 --binary "$SANDBOX/multica-bin" --sha sha2 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3fail.out" 2>&1; then
  fail "runit gen retire should have failed on HTTP 500"
fi
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/1/retired" ]] || fail "retired sentinel was not removed after failed POST"
  assert_contains "$STUB_LOG" "sv once $RUNIT_SVDIR/multica-gen-1"
  assert_contains "$STUB_LOG" "sv up $RUNIT_SVDIR/multica-gen-1"
  assert_not_contains "$STUB_LOG" "bare-sv-target"

# --- Scenario 3b: preflight fails BEFORE starting successor ----------------
export MAIN_RUNTIME_ROOT="$SANDBOX/runit-rt3b"
export RUNIT_SVDIR="$SANDBOX/svdir3b"
LEGACY_SVDIR3B="$SANDBOX/legacy-svdir3b"
export STUB_STATE="$SANDBOX/state3b"
export STUB_LOG="$SANDBOX/calls3b.log"
mkdir -p "$STUB_STATE" "$RUNIT_SVDIR" "$LEGACY_SVDIR3B/multica/supervise"
: > "$LEGACY_SVDIR3B/multica/supervise/control"
: > "$STUB_STATE/legacy_active"
: > "$STUB_LOG"

# 1. Unsupervised svdir fails before staging/starting gen 1.
: > "$STUB_STATE/unsupervised_svdir"
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
    --sv-cmd "$SV_CMD" --runit-legacy-service multica \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3b-unsup.out" 2>&1; then
  fail "rollout should fail when svdir is unsupervised"
fi
assert_contains "$SANDBOX/s3b-unsup.out" "no live runsvdir is watching"
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/1" ]] || fail "unsupervised preflight staged gen 1"
rm -f "$STUB_STATE/unsupervised_svdir"

# 2. Unreadable env_file fails before staging/starting gen 1.
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
    --sv-cmd "$SV_CMD" --runit-legacy-service multica --env-file "$SANDBOX/nonexistent-daemon.env" \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3b-noenv.out" 2>&1; then
  fail "rollout should fail when env file is unreadable"
fi
assert_contains "$SANDBOX/s3b-noenv.out" "is not readable"
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/1" ]] || fail "unreadable-env preflight staged gen 1"

# 3. Denied legacy sv status fails before staging/starting gen 1.
: > "$STUB_STATE/sv_status_denied"
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
    --sv-cmd "$SV_CMD" --runit-legacy-service multica \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3b-legdenied.out" 2>&1; then
  fail "rollout should fail when legacy sv status is denied"
fi
assert_contains "$SANDBOX/s3b-legdenied.out" "cannot control legacy service"
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/1" ]] || fail "legacy-denied preflight staged gen 1"
rm -f "$STUB_STATE/sv_status_denied"

# 3b. sv status works but supervise/control is not writable.
rm -f "$LEGACY_SVDIR3B/multica/supervise/control"
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
    --sv-cmd "$SV_CMD" --runit-legacy-service multica \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3b-nocontrol.out" 2>&1; then
  fail "rollout should fail when supervise/control is not writable"
fi
assert_contains "$SANDBOX/s3b-nocontrol.out" "cannot control legacy service"
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/1" ]] || fail "control-denied preflight staged gen 1"
: > "$LEGACY_SVDIR3B/multica/supervise/control"

# 4. Denied sv once (after successor started) aborts BEFORE /drain/retire.
mkdir -p "$MAIN_RUNTIME_ROOT/gens/1"
printf '{"port":30001,"token":"tok-main-1","instance_id":"main-inst-1","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json"
: > "$STUB_STATE/sv_denied"
if "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
    --sv-cmd "$SV_CMD" --runit-legacy-service multica \
    --runit-user multica:ddv --env-file "$SANDBOX/home/.multica/config.json" \
    --daemon-args "--device-name flip5-server-03 --max-concurrent-tasks 9" \
    rollout 1 --binary "$SANDBOX/multica-bin" --sha sha1 --wait-seconds 5 --drain-seconds 5 \
    > "$SANDBOX/s3b.out" 2>&1; then
  fail "rollout should fail closed when sv once is denied"
fi
assert_contains "$SANDBOX/s3b.out" "aborting BEFORE /drain/retire"
assert_not_contains "$STUB_LOG" "/drain/retire"
# Verify generated sv/run has chpst, env_file, does NOT override HOME when unset, and keeps EXTRA_ARGS.
assert_contains "$MAIN_RUNTIME_ROOT/gens/1/sv/run" "chpst -u 'multica:ddv'"
assert_contains "$MAIN_RUNTIME_ROOT/gens/1/sv/run" ". '$SANDBOX/home/.multica/config.json'"
assert_not_contains "$MAIN_RUNTIME_ROOT/gens/1/sv/run" "export HOME="
assert_contains "$MAIN_RUNTIME_ROOT/gens/1/sv/run" "--no-auto-reload --no-auto-update \$EXTRA_ARGS"
assert_contains "$MAIN_RUNTIME_ROOT/gens/1/env" "MULTICA_DAEMON_EXTRA_ARGS=--device-name flip5-server-03 --max-concurrent-tasks 9"

# Dry-run resolves and prints checked status (supervised, legacy controllable, env readable, home=inherit).
"$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --runit-legacy-svdir "$LEGACY_SVDIR3B" \
  --sv-cmd "$SV_CMD" --runit-user multica:ddv --env-file "$SANDBOX/home/.multica/config.json" \
  --daemon-args "--device-name flip5-server-03 --max-concurrent-tasks 9" \
  rollout 2 --binary "$SANDBOX/multica-bin" --sha sha2 --dry-run > "$SANDBOX/s3b-dry.out" 2>&1
assert_contains "$SANDBOX/s3b-dry.out" "svdir=$RUNIT_SVDIR svdir_supervised=yes legacy_svdir=$LEGACY_SVDIR3B legacy_sv_controllable=yes user=multica:ddv home=inherit env_file=$SANDBOX/home/.multica/config.json env_file_readable=yes"

# Verify MULTICA_DAEMON_EXTRA_ARGS inheritance when --daemon-args is omitted.
rm -f "$STUB_STATE/sv_denied" "$STUB_STATE/legacy_active"
mkdir -p "$MAIN_RUNTIME_ROOT/gens/2"
: > "$MAIN_RUNTIME_ROOT/gens/1/finished"
printf '{"port":30002,"token":"tok-main-2","instance_id":"main-inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/2/daemon-drain.json"
"$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --sv-cmd "$SV_CMD" \
  rollout 2 --binary "$SANDBOX/multica-bin" --sha sha2 --wait-seconds 5 --drain-seconds 5 \
  > "$SANDBOX/s3b-inherit.out" 2>&1 || { cat "$SANDBOX/s3b-inherit.out"; fail "gen 2 inherit failed"; }
assert_contains "$MAIN_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_EXTRA_ARGS=--device-name flip5-server-03 --max-concurrent-tasks 9"

# --- Scenario 4: real runsv verifies NO restart after retired exit 0 -------
if command -v runsv >/dev/null 2>&1 && command -v sv >/dev/null 2>&1; then
  SVDIR4="$SANDBOX/svdir4"
  GEN4="$SANDBOX/runit-rt4/gens/1"
  SV4="$GEN4/sv"
  STARTS="$SANDBOX/sv4.starts"
  mkdir -p "$SVDIR4" "$SV4"
  : > "$STARTS"

  # Write a fake run script that counts starts, waits briefly for trigger, exits 0.
  cat > "$SV4/run" <<EOF
#!/bin/sh
echo start >> '$STARTS'
while [ ! -f '$GEN4/stop-now' ]; do sleep 0.1; done
exit 0
EOF
  # Generate the exact finish script pattern from multica-daemon-ctl.sh.
  cat > "$SV4/finish" <<EOF
#!/bin/sh
rc="\${1:-1}"
GEN_DIR='$GEN4'
SVDIR='$SVDIR4'
SVC='multica-gen-1'
SV_CMD='sv'
PRIV=''
if [ "\$rc" = "0" ] && [ -f "\$GEN_DIR/retired" ]; then
  : > "\$GEN_DIR/down"
  : > "\$GEN_DIR/finished"
  "\$SV_CMD" once . >/dev/null 2>&1 || true
  "\$SV_CMD" down . >/dev/null 2>&1 || true
  "\$SV_CMD" exit . >/dev/null 2>&1 || true
  rm -f "\$SVDIR/\$SVC" 2>/dev/null || true
  exit 0
fi
exit 0
EOF
  chmod 0755 "$SV4/run" "$SV4/finish"
  ln -sfn "$SV4" "$SVDIR4/multica-gen-1"

  runsv "$SVDIR4/multica-gen-1" > "$SANDBOX/runsv4.log" 2>&1 &
  runsv_pid=$!
  # Wait for initial start.
  for _ in $(seq 1 30); do
    [[ -s "$STARTS" ]] && break
    sleep 0.1
  done
  # Retire: write sentinel BEFORE exit.
  : > "$GEN4/retired"
  : > "$GEN4/stop-now"
  # Wait for runsv to exit cleanly via finish -> sv exit .
  for _ in $(seq 1 50); do
    kill -0 "$runsv_pid" 2>/dev/null || break
    sleep 0.1
  done
  kill "$runsv_pid" 2>/dev/null || true
  wait "$runsv_pid" 2>/dev/null || true
  sleep 0.3

  start_count="$(wc -l < "$STARTS" | tr -d ' ')"
  [[ "$start_count" == "1" ]] || fail "expected 1 start under real runsv after retire, got $start_count"
  [[ -f "$GEN4/finished" ]] || fail "finish script did not write finished sentinel"
  [[ ! -e "$SVDIR4/multica-gen-1" ]] || fail "finish script did not unlink retired gen from svdir"
fi

# --- Scenario 5: gen sees the supervisor's env, not the controller's -------
# ctl runs with its own HOME/PATH/TMPDIR; the real template (stub chpst and
# runsvdir) then starts the generated gen run script.
export MAIN_RUNTIME_ROOT="$SANDBOX/runit-rt5"
export RUNIT_SVDIR="$SANDBOX/svdir5"
export STUB_STATE="$SANDBOX/state5"
export STUB_LOG="$SANDBOX/calls5.log"
SUP_HOME="$SANDBOX/sup-home"
CTL_HOME="$SANDBOX/ctl-home"
SUP_BIN="$SANDBOX/sup-bin"
mkdir -p "$STUB_STATE" "$RUNIT_SVDIR" "$MAIN_RUNTIME_ROOT/gens/1" "$SUP_HOME/.multica" "$CTL_HOME/.multica" "$SUP_BIN"
printf 'daemon-home-id\n' > "$SUP_HOME/.multica/daemon.id"
printf 'ctl-home-id\n' > "$CTL_HOME/.multica/daemon.id"
printf '{"port":30001,"token":"t","instance_id":"i","daemon_id":"daemon-home-id","generation":"1"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf '#!/bin/sh\nenv > "%s/gen.env"\n' "$SANDBOX" > "$SANDBOX/env-bin"
chmod +x "$SANDBOX/env-bin"
HOME="$CTL_HOME" PATH="$SANDBOX/bin:$PATH" TMPDIR="$CTL_HOME" GOCACHE="$CTL_HOME/go" \
  "$SCRIPT" --flavor main --backend runit --svdir "$RUNIT_SVDIR" --sv-cmd "$SV_CMD" --runit-home "$SUP_HOME" \
  rollout 1 --binary "$SANDBOX/env-bin" --sha sha5 --wait-seconds 5 --drain-seconds 5 \
  > "$SANDBOX/s5.out" 2>&1 || { cat "$SANDBOX/s5.out"; fail "gen 1 rollout failed"; }
[[ -d "$SUP_HOME/.multica/profiles/main-gen1" ]] || fail "profile dir not under the daemon HOME"

printf '#!/bin/sh\nshift 2\nexec "$@"\n' > "$SUP_BIN/chpst"
printf '#!/bin/sh\nexec sh "%s"\n' "$MAIN_RUNTIME_ROOT/gens/1/sv/run" > "$SUP_BIN/runsvdir"
chmod +x "$SUP_BIN/chpst" "$SUP_BIN/runsvdir"
printf 'TMPDIR=/sup/tmp\n' > "$SANDBOX/sup.env"
sed -e "s|__USER_SPEC__|nobody|" -e "s|__HOME_DIR__|$SUP_HOME|" -e "s|__ENV_FILE__|$SANDBOX/sup.env|" \
  -e "s|__GENS_SVDIR__|$RUNIT_SVDIR|" -e "s|__PATH__|$SUP_BIN:/usr/bin:/bin|" \
  "$REPO_ROOT/deploy/runit/multica-gens-run.template" > "$SANDBOX/gens-run"
env -i sh "$SANDBOX/gens-run" > "$SANDBOX/s5-sup.out" 2>&1 || { cat "$SANDBOX/s5-sup.out"; fail "supervisor chain failed"; }
assert_contains "$SANDBOX/gen.env" "HOME=$SUP_HOME"
assert_contains "$SANDBOX/gen.env" "PATH=$SUP_BIN:/usr/bin:/bin"
assert_contains "$SANDBOX/gen.env" "TMPDIR=/sup/tmp"
assert_contains "$SANDBOX/gen.env" "MULTICA_DAEMON_ID=daemon-home-id"
assert_not_contains "$SANDBOX/gen.env" "$CTL_HOME"

echo "PASS: multica-daemon-ctl.test.sh"
