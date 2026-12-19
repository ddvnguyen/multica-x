#!/usr/bin/env bash
# dsh-runtime-ctl tests (M-916 S5b): rollout stages a generation, starts it,
# health-gates it, then retires the predecessor via /drain/retire. systemctl
# and curl are stubbed; no real unit is touched.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/dsh-runtime-ctl.sh"
SANDBOX="$(mktemp -d "$REPO_ROOT/.dsh-runtime-ctl-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

export HOME="$SANDBOX/home"
export DSH_RUNTIME_ROOT="$SANDBOX/runtime"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user"
export STUB_LOG="$SANDBOX/calls.log"
export STUB_STATE="$SANDBOX/state"
mkdir -p "$HOME/.multica" "$DSH_RUNTIME_ROOT/gens/1" "$SYSTEMD_USER_DIR" "$STUB_STATE" "$SANDBOX/bin"
printf 'machine-daemon-id-1\n' > "$HOME/.multica/daemon.id"
printf '{"port":29997,"token":"tok-gen1","instance_id":"inst-1","daemon_id":"machine-daemon-id-1","generation":"1"}\n' \
  > "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf '#!/bin/sh\necho fake-multica\n' > "$SANDBOX/multica-bin"
chmod +x "$SANDBOX/multica-bin"

cat > "$SANDBOX/bin/systemctl" <<'EOF'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$STUB_LOG"
case "$*" in
  *daemon-reload*) exit 0 ;;
  *"start multica-daemon-dsh@2.service"*)
    mkdir -p "$DSH_RUNTIME_ROOT/gens/2"
    printf '{"port":29998,"token":"tok-gen2","instance_id":"inst-2","daemon_id":"machine-daemon-id-1","generation":"2"}\n' \
      > "$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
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
  */health) printf '{"status":"running"}\n'; exit 0 ;;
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

fail() { printf 'FAIL: %s\n' "$1" >&2; exit 1; }
assert_contains() { grep -q -- "$2" "$1" || fail "expected '$2' in $1"; }
assert_not_contains() { ! grep -q -- "$2" "$1" || fail "did not expect '$2' in $1"; }

# Dry run: validates and prints the plan, writes nothing, calls nothing.
"$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha deadbeef --dry-run > "$SANDBOX/dry.out" 2>&1
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dry-run created gens/2"
[[ ! -e "$STUB_LOG" ]] || fail "dry-run invoked systemctl/curl"
assert_contains "$SANDBOX/dry.out" "dry-run: would stage"

# Real rollout.
"$SCRIPT" rollout 2 --binary "$SANDBOX/multica-bin" --sha deadbeef --wait-seconds 10 --drain-seconds 10 \
  > "$SANDBOX/rollout.out" 2>&1 || { cat "$SANDBOX/rollout.out"; fail "rollout exited non-zero"; }

assert_contains "$STUB_LOG" "systemctl --user start multica-daemon-dsh@2.service"
assert_contains "$STUB_LOG" "systemctl --user daemon-reload"
assert_contains "$STUB_LOG" "29997/drain/retire"
assert_not_contains "$STUB_LOG" "systemctl --user kill"
assert_not_contains "$STUB_LOG" "bad-token"
[[ -e "$STUB_STATE/retired1" ]] || fail "predecessor was never retired"
[[ "$(readlink "$DSH_RUNTIME_ROOT/gens/2/current")" == "../../releases/deadbeef" ]] \
  || fail "gens/2/current -> $(readlink "$DSH_RUNTIME_ROOT/gens/2/current"), want ../../releases/deadbeef"
[[ -x "$DSH_RUNTIME_ROOT/releases/deadbeef/multica" ]] || fail "release binary not staged"

env_file="$DSH_RUNTIME_ROOT/gens/2/env"
assert_contains "$env_file" "MULTICA_DAEMON_PROVIDERS=dsh"
assert_contains "$env_file" "MULTICA_DAEMON_HEALTH_PORT=0"
assert_contains "$env_file" "MULTICA_DAEMON_GENERATION=2"
assert_contains "$env_file" "MULTICA_DAEMON_ID=machine-daemon-id-1"
assert_contains "$env_file" "MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=inst-1"
assert_contains "$env_file" "MULTICA_DRAIN_CONTROL_FILE=$DSH_RUNTIME_ROOT/gens/2/daemon-drain.json"
assert_contains "$DSH_RUNTIME_ROOT/daemon.id" "machine-daemon-id-1"
assert_contains "$SYSTEMD_USER_DIR/multica-daemon-dsh@.service" "multica-daemon-dsh@<gen>.service"
assert_contains "$SANDBOX/rollout.out" "gen 2 healthy on 127.0.0.1:29998"
assert_contains "$SANDBOX/rollout.out" "gen 1 retired; gen 2 is now the dsh runtime"

# Status lists generations from their drain files.
"$SCRIPT" status > "$SANDBOX/status.out" 2>&1
assert_contains "$SANDBOX/status.out" "gen 2"
assert_contains "$SANDBOX/status.out" "instance_id=inst-2"

printf 'dsh-runtime-ctl.test.sh: PASS\n'
