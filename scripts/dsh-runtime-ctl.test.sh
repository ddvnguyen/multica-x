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
  *"start multica-daemon-dsh@2.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/2"
    printf '{"port":29998,"token":"tok-gen2","instance_id":"inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
    exit 0 ;;
  *"start multica-daemon-dsh@1.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/1"
    printf '{"port":29998,"token":"tok-gen1new","instance_id":"inst-1new","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json"
    exit 0 ;;
  *"is-active multica-daemon-dsh@1.service"*)
    [[ -e "$STUB_STATE/retired1" ]] && { echo inactive; exit 3; }
    echo active; exit 0 ;;
  *"is-active multica-daemon-dsh@2.service"*) echo active; exit 0 ;;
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
    [[ "$*" == *"Authorization: Bearer tok-gen1"* ]] || { printf 'bad-token\n' >> "$STUB_LOG"; exit 9; }
    [[ "$url" == *"29997/drain/retire"* ]] || exit 9
    : > "$STUB_STATE/retired1"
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
assert_contains "$env_file" "TMPDIR=/mnt/workspace/tmp"
assert_contains "$env_file" "PATH="
assert_not_contains "$env_file" "MULTICA_DAEMON_HEALTH_PORT"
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
start_line="$(line_of "$STUB_LOG" 'multica-daemon-dsh@1.service')"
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
assert_not_contains "$STUB_LOG" "drain/retire"
assert_contains "$SANDBOX/health.out" "never reported status running"
assert_contains "$SANDBOX/health.out" "predecessor left running"

printf 'dsh-runtime-ctl.test.sh: PASS\n'
