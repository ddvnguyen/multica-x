#!/usr/bin/env bash
# dsh-runtime-ctl tests (M-916 S5b): rollout stages a generation, starts it,
# health-gates it on status=running, then retires the predecessor via
# /drain/retire. --from-main drains the main daemon and applies the m828
# split BEFORE starting gen 1. systemctl and curl are stubbed; no real unit
# is touched.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/dsh-runtime-ctl.sh"
SANDBOX="$(mktemp -d "$REPO_ROOT/.dsh-runtime-ctl-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
assert_contains() { grep -q -- "$2" "$1" || fail "expected '$2' in $1"; }
assert_not_contains() { ! grep -q -- "$2" "$1" || fail "did not expect '$2' in $1"; }
line_of() { grep -n -- "$2" "$1" | head -n 1 | cut -d: -f1; }

mkdir -p "$SANDBOX/bin" "$SANDBOX/state" "$SANDBOX/home/.multica"
printf '{"token":"mul_fake"}\n' > "$SANDBOX/home/.multica/config.json"
printf 'machine-daemon-id-1\n' > "$SANDBOX/home/.multica/daemon.id"
printf '#!/bin/sh\necho fake-multica\n' > "$SANDBOX/multica-bin"
chmod +x "$SANDBOX/multica-bin"

cat > "$SANDBOX/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  *daemon-reload*|*enable*|*disable*|*restart*) exit 0 ;;
  *"start multica-daemon-dsh@3.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/3"
    printf '{"port":29999,"token":"tok-gen3","instance_id":"inst-3","daemon_id":"machine-daemon-id-1","generation":"3"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/3/daemon-drain.json"
    : > "$STUB_STATE/gen3_active"
    exit 0 ;;
  *"start multica-daemon-dsh@2.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/2"
    printf '{"port":29998,"token":"tok-gen2","instance_id":"inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
    : > "$STUB_STATE/gen2_active"
    exit 0 ;;
  *"start multica-daemon-dsh@1.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/1"
    printf '{"port":29998,"token":"tok-gen1new","instance_id":"inst-1new","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json"
    : > "$STUB_STATE/gen1_active"
    exit 0 ;;
  *"stop multica-daemon-dsh@3.service"*) rm -f "$STUB_STATE/gen3_active"; exit 0 ;;
  *"stop multica-daemon-dsh@2.service"*) rm -f "$STUB_STATE/gen2_active"; exit 0 ;;
  *"stop multica-daemon-dsh@1.service"*) rm -f "$STUB_STATE/gen1_active"; exit 0 ;;
  *"is-active multica-daemon-dsh@1.service"*)
    # slow_drain1: retire is accepted but the unit never exits (scenario 7).
    if [[ -e "$STUB_STATE/retired1" && ! -e "$STUB_STATE/slow_drain1" ]]; then echo inactive; exit 3; fi
    # The gen-1 predecessor fixture (setup_scenario) is the active gen 1;
    # bootstrap scenarios roll gen 1 before any such fixture exists.
    if [[ -e "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-dsh@2.service"*)
    [[ -e "$STUB_STATE/gen2_active" ]] && { echo active; exit 0; }
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-dsh@3.service"*)
    [[ -e "$STUB_STATE/gen3_active" ]] && { echo active; exit 0; }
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
  */health)
    if [[ -e "$STUB_STATE/health_starting" ]]; then printf '{"status":"starting"}\n';
    else printf '{"status":"running"}\n'; fi
    exit 0 ;;
  *"29990/drain/begin"*) printf '{"token":"main-lease","status":"draining"}\n'; exit 0 ;;
  *"29990/drain/status"*)
    [[ "$*" == *"X-Multica-Drain-Token: main-lease"* ]] || exit 9
    printf '{"status":"drained"}\n'; exit 0 ;;
  */drain/retire)
    case "$url" in
      *29997/drain/retire*)
        [[ "$*" == *"Authorization: Bearer tok-gen1"* ]] || { printf 'bad-token\n' >> "$STUB_LOG"; exit 9; }
        : > "$STUB_STATE/retired1"; rm -f "$STUB_STATE/gen1_active" ;;
      *29998/drain/retire*)
        [[ "$*" == *"Authorization: Bearer tok-gen2"* ]] || { printf 'bad-token\n' >> "$STUB_LOG"; exit 9; }
        : > "$STUB_STATE/retired2"; rm -f "$STUB_STATE/gen2_active" ;;
      *29999/drain/retire*)
        [[ "$*" == *"Authorization: Bearer tok-gen3"* ]] || { printf 'bad-token\n' >> "$STUB_LOG"; exit 9; }
        : > "$STUB_STATE/retired3"; rm -f "$STUB_STATE/gen3_active" ;;
      *) printf 'unexpected-url:%s\n' "$url" >> "$STUB_LOG"; exit 9 ;;
    esac
    printf '{"status":"draining"}\n200'; exit 0 ;;
  *) printf 'unexpected-url:%s\n' "$url" >> "$STUB_LOG"; exit 9 ;;
esac
EOF
chmod +x "$SANDBOX/bin/systemctl" "$SANDBOX/bin/curl"

export SYSTEMCTL_BIN="$SANDBOX/bin/systemctl" CURL_BIN="$SANDBOX/bin/curl"
export HOME="$SANDBOX/home"
export STUB_STATE="$SANDBOX/state"

setup_scenario() { # $1 = root dir; writes gens/1 predecessor fixture
  mkdir -p "$1/gens/1"
  printf '{"port":29997,"token":"tok-gen1","instance_id":"inst-1","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
    > "$1/gens/1/daemon-drain.json"
}

# --- Scenario 1: normal blue-green rollout gen1 -> gen2 -------------------
export DSH_RUNTIME_ROOT="$SANDBOX/runtime1"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user1"
export STUB_LOG="$SANDBOX/calls1.log"
setup_scenario "$DSH_RUNTIME_ROOT"
export MULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces
export MULTICA_DSH_PATH=/opt/dsh-wrapper
export MOCT_BASE_URL=http://127.0.0.1:8310
export MOCT_AGENT_TOKENS_FILE=/mnt/workspace/clouds/dsh-z/data/moct-agent-tokens.json
export TMPDIR=/mnt/workspace/tmp

# Dry run first: validates and prints the plan, writes nothing, calls nothing.
"$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha deadbeef --dry-run > "$SANDBOX/dry.out" 2>&1
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dry-run created gens/2"
[[ ! -e "$STUB_LOG" ]] || fail "dry-run invoked systemctl/curl"
assert_contains "$SANDBOX/dry.out" "dry-run: would stage"

"$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha deadbeef --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/rollout.out" 2>&1 || { cat "$SANDBOX/rollout.out"; fail "rollout exited non-zero"; }

assert_contains "$STUB_LOG" "systemctl --user enable multica-daemon-dsh@2.service"
assert_contains "$STUB_LOG" "systemctl --user start multica-daemon-dsh@2.service"
assert_contains "$STUB_LOG" "systemctl --user daemon-reload"
assert_contains "$STUB_LOG" "29997/drain/retire"
assert_contains "$STUB_LOG" "systemctl --user disable multica-daemon-dsh@1.service"
assert_not_contains "$STUB_LOG" "systemctl --user kill"
assert_not_contains "$STUB_LOG" "bad-token"
[[ -e "$STUB_STATE/retired1" ]] || fail "predecessor was never retired"
[[ "$(readlink "$DSH_RUNTIME_ROOT/gens/2/current")" == "../../releases/deadbeef" ]] \
  || fail "gens/2/current -> $(readlink "$DSH_RUNTIME_ROOT/gens/2/current"), want ../../releases/deadbeef"
[[ -x "$DSH_RUNTIME_ROOT/releases/deadbeef/multica" ]] || fail "release binary not staged"
[[ -f "$HOME/.multica/profiles/dsh-gen2/config.json" ]] || fail "per-gen profile config.json not seeded"

env_file="$DSH_RUNTIME_ROOT/gens/2/env"
assert_contains "$env_file" "MULTICA_DAEMON_PROVIDERS=dsh"
assert_contains "$env_file" "MULTICA_DAEMON_GENERATION=2"
assert_contains "$env_file" "MULTICA_DAEMON_ID=machine-daemon-id-1"
assert_contains "$env_file" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-1"
assert_contains "$env_file" "MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:29997"
assert_contains "$env_file" "MULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces"
assert_contains "$env_file" "MULTICA_DSH_PATH=/opt/dsh-wrapper"
assert_contains "$env_file" "MOCT_BASE_URL=http://127.0.0.1:8310"
assert_contains "$env_file" "MOCT_AGENT_TOKENS_FILE=/mnt/workspace/clouds/dsh-z/data/moct-agent-tokens.json"
assert_contains "$env_file" "TMPDIR=/mnt/workspace/tmp"
assert_contains "$env_file" "PATH="
assert_not_contains "$env_file" "MULTICA_DAEMON_HEALTH_PORT"
[[ "$(stat -c %a "$env_file")" == "600" ]] || fail "gens/2/env mode $(stat -c %a "$env_file"), want 600 (can carry POWERCONTEXT_TOKEN)"
assert_contains "$DSH_RUNTIME_ROOT/daemon.id" "machine-daemon-id-1"
assert_contains "$SYSTEMD_USER_DIR/multica-daemon-dsh@.service" "multica-daemon-dsh@<gen>.service"
assert_contains "$SANDBOX/rollout.out" "gen 2 healthy (status running) on 127.0.0.1:29998"
assert_contains "$SANDBOX/rollout.out" "gen 1 retired; gen 2 is now the dsh runtime"

"$SCRIPT" status > "$SANDBOX/status.out" 2>&1
assert_contains "$SANDBOX/status.out" "gen 2"
assert_contains "$SANDBOX/status.out" "instance_id=inst-2"

# --- Scenario 2: --from-main bootstrap ordering ---------------------------
export DSH_RUNTIME_ROOT="$SANDBOX/runtime2"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user2"
export STUB_LOG="$SANDBOX/calls2.log"
export STUB_STATE="$SANDBOX/state2"; mkdir -p "$STUB_STATE"
printf '{"port":29990,"token":"maintok"}\n' > "$SANDBOX/main-drain.json"
export MAIN_DRAIN_FILE="$SANDBOX/main-drain.json"

"$SCRIPT" rollout 1 --binary "$SANDBOX/multica-bin" --sha beefcafe --from-main --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/bootstrap.out" 2>&1 || { cat "$SANDBOX/bootstrap.out"; fail "bootstrap rollout exited non-zero"; }

assert_contains "$STUB_LOG" "29990/drain/begin"
assert_contains "$STUB_LOG" "Authorization: Bearer maintok"
assert_contains "$STUB_LOG" "systemctl --user restart multica-daemon.service"
assert_not_contains "$STUB_LOG" "drain/retire"
[[ -f "$SYSTEMD_USER_DIR/multica-daemon.service.d/m828-single-runtime.conf" ]] \
  || fail "m828 split drop-in not installed"
begin_line="$(line_of "$STUB_LOG" '29990/drain/begin')"
restart_line="$(line_of "$STUB_LOG" 'systemctl --user restart multica-daemon.service')"
start_line="$(line_of "$STUB_LOG" 'start multica-daemon-dsh@1.service')"
[[ -n "$begin_line" && -n "$restart_line" && -n "$start_line" ]] \
  || fail "bootstrap log missing steps (begin=$begin_line restart=$restart_line start=$start_line)"
(( begin_line < restart_line && restart_line < start_line )) \
  || fail "bootstrap order wrong: begin($begin_line) < restart($restart_line) < start-gen1($start_line) required"
assert_contains "$SANDBOX/bootstrap.out" "bootstrap: main daemon drained, split applied, restarted without dsh"

# --- Scenario 3: successor never reports running -> stopped, no retire ----
export DSH_RUNTIME_ROOT="$SANDBOX/runtime3"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user3"
export STUB_LOG="$SANDBOX/calls3.log"
export STUB_STATE="$SANDBOX/state3"; mkdir -p "$STUB_STATE"
: > "$STUB_STATE/health_starting"
setup_scenario "$DSH_RUNTIME_ROOT"

if "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha cafef00d --wait-seconds 3 --drain-seconds 5 \
    > "$SANDBOX/health.out" 2>&1; then
  fail "rollout succeeded despite successor never reporting running"
fi
assert_contains "$STUB_LOG" "systemctl --user stop multica-daemon-dsh@2.service"
assert_contains "$STUB_LOG" "systemctl --user disable multica-daemon-dsh@2.service"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "failed gen 2 directory was not removed"
assert_not_contains "$STUB_LOG" "drain/retire"
assert_contains "$SANDBOX/health.out" "never reported status running"
assert_contains "$SANDBOX/health.out" "predecessor left running"
assert_contains "$SANDBOX/health.out" "failed generation removed"

# --- Scenario 4: failed gen 2 must not strand gen 1 on the next rollout ---
# Gen 2 fails health (removed), then rollout 3 must pick the ACTIVE gen 1 as
# predecessor — spare its instance and retire it with gen 1's credential.
export DSH_RUNTIME_ROOT="$SANDBOX/runtime4"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user4"
export STUB_LOG="$SANDBOX/calls4.log"
export STUB_STATE="$SANDBOX/state4"; mkdir -p "$STUB_STATE"
setup_scenario "$DSH_RUNTIME_ROOT"
: > "$STUB_STATE/health_starting"

if "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha 222222 --wait-seconds 3 --drain-seconds 5 \
    > "$SANDBOX/fail2.out" 2>&1; then
  fail "rollout 2 succeeded despite unhealthy gen 2"
fi
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "failed gen 2 directory was not removed (scenario 4)"

rm -f "$STUB_STATE/health_starting"
"$SCRIPT" rollout 3 --binary "$SANDBOX/multica-bin" --sha 333333 --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/rollout3.out" 2>&1 || { cat "$SANDBOX/rollout3.out"; fail "rollout 3 exited non-zero"; }
assert_contains "$DSH_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-1"
assert_contains "$DSH_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:29997"
assert_contains "$STUB_LOG" "29997/drain/retire"
assert_contains "$SANDBOX/rollout3.out" "gen 1 retired; gen 3 is now the dsh runtime"
[[ -e "$STUB_STATE/retired1" ]] || fail "gen 1 was never retired by rollout 3"

# --- Scenario 5a: two active generations under the default cap of 3 - the
# rollout succeeds and retires only the latest predecessor (gen 2); gen 1
# keeps draining as a peer of the new generation ----------------------------
export DSH_RUNTIME_ROOT="$SANDBOX/runtime5"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user5"
export STUB_LOG="$SANDBOX/calls5.log"
export STUB_STATE="$SANDBOX/state5"; mkdir -p "$STUB_STATE"
setup_scenario "$DSH_RUNTIME_ROOT"
mkdir -p "$DSH_RUNTIME_ROOT/gens/2"
printf '{"port":29998,"token":"tok-gen2","instance_id":"inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
  > "$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
: > "$STUB_STATE/gen2_active"

"$SCRIPT" rollout 3 --binary "$SANDBOX/multica-bin" --sha 333333 --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/multi.out" 2>&1 || { cat "$SANDBOX/multi.out"; fail "rollout 3 with gens 1+2 active failed"; }
# Only gen 2 (the latest predecessor) is retired; gen 1 keeps draining so the
# new daemon keeps it as a peer for the migration window.
[[ -e "$DSH_RUNTIME_ROOT/gens/2/retired" ]] || fail "gen 2 was not marked retired"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/1/retired" ]] || fail "gen 1 must keep draining when gen 2 is retired"
[[ ! -e "$STUB_STATE/retired1" ]] || fail "gen 1 drain/retire must not be called"
assert_contains "$STUB_LOG" "29998/drain/retire"
assert_not_contains "$STUB_LOG" "29997/drain/retire"
assert_contains "$STUB_LOG" "systemctl --user disable multica-daemon-dsh@2.service"
assert_not_contains "$STUB_LOG" "systemctl --user disable multica-daemon-dsh@1.service"
assert_contains "$SANDBOX/multi.out" "gen 2 retired; gen 3 is now the dsh runtime"
# gen 3's env inherits both predecessors; the singular drain vars point at
# the latest predecessor (gen 2).
assert_contains "$DSH_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_PEERS=inst-1@127.0.0.1:29997,inst-2@127.0.0.1:29998"
assert_contains "$DSH_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-2"
assert_contains "$DSH_RUNTIME_ROOT/gens/3/env" "MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:29998"

# --- Scenario 5b: the same two active generations, but MAX_CONCURRENT_GENS=2
# must refuse the rollout before anything is staged -------------------------
export DSH_RUNTIME_ROOT="$SANDBOX/runtime5cap"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user5cap"
export STUB_LOG="$SANDBOX/calls5cap.log"
export STUB_STATE="$SANDBOX/state5cap"; mkdir -p "$STUB_STATE"
: > "$STUB_LOG"
setup_scenario "$DSH_RUNTIME_ROOT"
mkdir -p "$DSH_RUNTIME_ROOT/gens/2"
printf '{"port":29998,"token":"tok-gen2","instance_id":"inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
  > "$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
: > "$STUB_STATE/gen2_active"

if MAX_CONCURRENT_GENS=2 "$SCRIPT" rollout 3 --binary "$SANDBOX/multica-bin" --sha 333333 --wait-seconds 3 --drain-seconds 5 \
    > "$SANDBOX/multicap.out" 2>&1; then
  fail "rollout proceeded with two active generations under MAX_CONCURRENT_GENS=2"
fi
assert_contains "$SANDBOX/multicap.out" "refusing rollout"
assert_not_contains "$STUB_LOG" "start multica-daemon-dsh@3.service"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/3" ]] || fail "capped rollout staged gen 3"

# Rollout lock: a concurrent rollout must refuse while the lock is held.
if command -v flock >/dev/null 2>&1; then
  export DSH_RUNTIME_ROOT="$SANDBOX/runtime5b"
  export STUB_LOG="$SANDBOX/calls5b.log"
  export STUB_STATE="$SANDBOX/state5b"; mkdir -p "$STUB_STATE"
  setup_scenario "$DSH_RUNTIME_ROOT"
  ( exec 9>"$DSH_RUNTIME_ROOT/.rollout.lock"; flock -n 9 || exit 9; sleep 3 ) &
  holder=$!
  sleep 1
  if "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha 222222 --wait-seconds 3 --drain-seconds 5 \
      > "$SANDBOX/lock.out" 2>&1; then
    fail "rollout proceeded while another rollout held the lock"
  fi
  assert_contains "$SANDBOX/lock.out" "another dsh-runtime-ctl rollout"
  wait "$holder" || true
fi

# --- Scenario 6: --from-main failure restores the previous m828 drop-in --
export DSH_RUNTIME_ROOT="$SANDBOX/runtime6"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user6"
export STUB_LOG="$SANDBOX/calls6.log"
export STUB_STATE="$SANDBOX/state6"; mkdir -p "$STUB_STATE"
mkdir -p "$SYSTEMD_USER_DIR/multica-daemon.service.d"
printf 'old-dropin-content\n' > "$SYSTEMD_USER_DIR/multica-daemon.service.d/m828-single-runtime.conf"
: > "$STUB_STATE/health_starting"

if "$SCRIPT" rollout 1 --binary "$SANDBOX/multica-bin" --sha 111111 --from-main --wait-seconds 3 --drain-seconds 5 \
    > "$SANDBOX/frommain-fail.out" 2>&1; then
  fail "from-main rollout succeeded despite unhealthy gen 1"
fi
assert_contains "$SANDBOX/frommain-fail.out" "backed up existing m828 drop-in"
assert_contains "$SANDBOX/frommain-fail.out" "restored previous m828 drop-in"
assert_contains "$SANDBOX/frommain-fail.out" "back on the main daemon"
assert_contains "$SYSTEMD_USER_DIR/multica-daemon.service.d/m828-single-runtime.conf" "old-dropin-content"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/1" ]] || fail "failed gen 1 directory was not removed"
assert_not_contains "$STUB_LOG" "drain/retire"

# --- Scenario 7: slow drain still disables the predecessor -----------------
# Retire is accepted but gen 1 does not exit within --drain-seconds, so the
# rollout dies. The predecessor must ALREADY be disabled by then, or it
# would come back at reboot alongside its successor.
export DSH_RUNTIME_ROOT="$SANDBOX/runtime7"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user7"
export STUB_LOG="$SANDBOX/calls7.log"
export STUB_STATE="$SANDBOX/state7"; mkdir -p "$STUB_STATE"
setup_scenario "$DSH_RUNTIME_ROOT"
: > "$STUB_STATE/slow_drain1"

if "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha 222222 --wait-seconds 10 --drain-seconds 3 \
    > "$SANDBOX/slow.out" 2>&1; then
  fail "rollout succeeded despite the predecessor never exiting after retire"
fi
assert_contains "$SANDBOX/slow.out" "did not exit within"
assert_contains "$STUB_LOG" "systemctl --user disable multica-daemon-dsh@1.service"
retire_line="$(line_of "$STUB_LOG" '29997/drain/retire')"
disable_line="$(line_of "$STUB_LOG" 'systemctl --user disable multica-daemon-dsh@1.service')"
[[ -n "$retire_line" && -n "$disable_line" ]] \
  || fail "slow-drain log missing retire/disable steps (retire=$retire_line disable=$disable_line)"
(( retire_line < disable_line )) \
  || fail "predecessor was not disabled right after retire was accepted (retire=$retire_line disable=$disable_line)"

# --- Scenario 8: refuse to re-roll an already-active generation ----------
# Gen 2's unit is already active: rollout 2 must refuse up front, before
# staging anything or touching the live generation.
export DSH_RUNTIME_ROOT="$SANDBOX/runtime8"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user8"
export STUB_LOG="$SANDBOX/calls8.log"
export STUB_STATE="$SANDBOX/state8"; mkdir -p "$STUB_STATE"
setup_scenario "$DSH_RUNTIME_ROOT"
: > "$STUB_STATE/gen2_active"

if "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha 222222 --wait-seconds 3 --drain-seconds 5 \
    > "$SANDBOX/active.out" 2>&1; then
  fail "rollout proceeded for an already-active generation"
fi
assert_contains "$SANDBOX/active.out" "refusing rollout: gen 2"
assert_contains "$SANDBOX/active.out" "is already active"
assert_not_contains "$STUB_LOG" "start multica-daemon-dsh@2.service"
assert_not_contains "$STUB_LOG" "stop multica-daemon-dsh@2.service"
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "gens/2 was staged despite the up-front refusal"
[[ ! -e "$DSH_RUNTIME_ROOT/releases/222222" ]] || fail "release 222222 was staged despite the up-front refusal"

# --- Scenario 9: predecessor env is inherited on a sparse caller env ------
# Running the ctl over a bare SSH/Komodo shell carries none of the daemon's
# runtime vars; the successor must inherit them from gens/<prev>/env while
# overriding the generation-specific keys.
export DSH_RUNTIME_ROOT="$SANDBOX/runtime9"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user9"
export STUB_LOG="$SANDBOX/calls9.log"
export STUB_STATE="$SANDBOX/state9"; mkdir -p "$STUB_STATE"
setup_scenario "$DSH_RUNTIME_ROOT"
cat > "$DSH_RUNTIME_ROOT/gens/1/env" <<'EOF'
MULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces
POWERCONTEXT_TOKEN=secret-token
DSH_HOME=/old/dsh-home
CUSTOM_INHERITED=keep-me
TMPDIR=/old/tmp
PATH=/old/bin:/usr/bin
MULTICA_DAEMON_GENERATION=1
MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=stale-pred
MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:1
EOF
env -i PATH="$PATH" HOME="$HOME" SYSTEMCTL_BIN="$SYSTEMCTL_BIN" CURL_BIN="$CURL_BIN" \
  STUB_STATE="$STUB_STATE" STUB_LOG="$STUB_LOG" DSH_RUNTIME_ROOT="$DSH_RUNTIME_ROOT" \
  SYSTEMD_USER_DIR="$SYSTEMD_USER_DIR" \
  "$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha deadbeef --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/inherit.out" 2>&1 || { cat "$SANDBOX/inherit.out"; fail "inherited-env rollout exited non-zero"; }
env9="$DSH_RUNTIME_ROOT/gens/2/env"
assert_contains "$env9" "MULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces"
assert_contains "$env9" "POWERCONTEXT_TOKEN=secret-token"
assert_contains "$env9" "DSH_HOME=/old/dsh-home"
assert_contains "$env9" "CUSTOM_INHERITED=keep-me"
assert_contains "$env9" "TMPDIR=/old/tmp"
assert_contains "$env9" "PATH=/old/bin:/usr/bin"
assert_not_contains "$env9" "PATH=$SANDBOX/bin"
assert_contains "$env9" "MULTICA_DAEMON_GENERATION=2"
assert_contains "$env9" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-1"
assert_contains "$env9" "MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:29997"
assert_not_contains "$env9" "stale-pred"
assert_not_contains "$env9" "MULTICA_DAEMON_GENERATION=1"
[[ "$(stat -c %a "$env9")" == "600" ]] || fail "inherited env mode $(stat -c %a "$env9"), want 600"

printf 'dsh-runtime-ctl.test.sh: PASS\n'
