#!/usr/bin/env bash
# M-1219: lane z must not install/restart a second daemon (one daemon per host).
# Guards refresh_lane_daemon_after_deploy and the render path when the daemon is
# disabled by default or when the unit is masked.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SANDBOX="$(mktemp -d "$REPO_ROOT/.autodeploy-daemon-disabled-test.XXXXXX")"
trap 'rm -rf "$SANDBOX"' EXIT

export LANE_ROOT="$SANDBOX/lane"
export LANE_HOME="$SANDBOX/home"
export HOME="$SANDBOX/home"
export UNIT_DIR="$SANDBOX/home/.config/systemd/user"
export MULTICA_DAEMON_Z_UNIT=multica-daemon-z.service
export MULTICA_Z_PROFILE=z
mkdir -p "$LANE_ROOT/multica-be/current/bin" "$LANE_ROOT/data" "$UNIT_DIR"

TARGET_SHA="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
OTHER_SHA="bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
calls="$SANDBOX/calls"
state="$SANDBOX/health.json"
: > "$calls"

json_state() { # $1=status $2=cli_commit $3=active_task_count
  python3 - "$1" "$2" "$3" <<'PY'
import json, sys
print(json.dumps({"status": sys.argv[1], "cli_commit": sys.argv[2], "active_task_count": int(sys.argv[3])}))
PY
}

cat > "$LANE_ROOT/multica-be/current/bin/multica" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
cat "${FAKE_HEALTH_STATE:?}"
EOF
chmod +x "$LANE_ROOT/multica-be/current/bin/multica"

BIN_DIR="$SANDBOX/bin"
mkdir -p "$BIN_DIR"
cat > "$BIN_DIR/systemctl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'systemctl %s\n' "$*" >> "${FAKE_CALLS:?}"
if [[ "$*" == "--user restart multica-daemon-z.service" ]]; then
  printf '%s\n' "$FAKE_HEALTH_AFTER_RESTART" > "${FAKE_HEALTH_STATE:?}"
fi
EOF
chmod +x "$BIN_DIR/systemctl"

cat > "$BIN_DIR/jq" <<'EOF'
#!/usr/bin/env python3
import json, sys
raw = sys.stdin.read()
try:
    obj = json.loads(raw)
except Exception:
    obj = {}
args = sys.argv[1:]
expr = args[1] if len(args) > 1 and args[0] == "-r" else (args[0] if args else "")
def out(v):
    if v is None:
        print("")
    elif isinstance(v, bool):
        print("true" if v else "false")
    else:
        print(v)
if expr in (".status // empty", ".status//empty"):
    out(obj.get("status") or "")
elif expr in (".cli_commit // empty", ".cli_commit//empty"):
    out(obj.get("cli_commit") or "")
elif expr in ('.cli_commit // "unknown"', ".cli_commit // unknown"):
    out(obj.get("cli_commit") or "unknown")
elif "active_task_count" in expr:
    try:
        out(int(obj.get("active_task_count", 0) or 0))
    except Exception:
        out(0)
else:
    out("")
EOF
chmod +x "$BIN_DIR/jq"

export PATH="$BIN_DIR:$PATH"
export FAKE_CALLS="$calls"
export FAKE_HEALTH_STATE="$state"

log() { printf '[test] %s\n' "$*"; }
# shellcheck source=./lane-lib.sh
. "$REPO_ROOT/scripts/lane-z/lane-lib.sh"

assert_no_restart() {
  if grep -q 'systemctl --user restart multica-daemon-z.service' "$calls"; then
    echo "expected no daemon restart, got:" >&2
    cat "$calls" >&2
    exit 1
  fi
}
assert_restarted() {
  if ! grep -q 'systemctl --user restart multica-daemon-z.service' "$calls"; then
    echo "expected daemon restart, got:" >&2
    cat "$calls" >&2
    exit 1
  fi
}

# Case 1: default (disabled) makes no systemctl enable/restart of the daemon unit.
: > "$calls"
rm -f "$(daemon_refresh_pending_file)"
unset MULTICA_Z_DAEMON_ENABLED
json_state running "${OTHER_SHA:0:9}" 0 > "$state"
export FAKE_HEALTH_AFTER_RESTART="$(json_state running "${TARGET_SHA:0:9}" 0)"
refresh_lane_daemon_after_deploy "$TARGET_SHA"
assert_no_restart
test ! -f "$(daemon_refresh_pending_file)"

# Case 2: masked unit -> no restart, and render path must not overwrite the mask.
: > "$calls"
rm -f "$(daemon_refresh_pending_file)"
export MULTICA_Z_DAEMON_ENABLED=1
ln -sfn /dev/null "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
json_state running "${OTHER_SHA:0:9}" 0 > "$state"
refresh_lane_daemon_after_deploy "$TARGET_SHA"
assert_no_restart
# "render path": simulate the guarded render used by deploy.sh/install flow.
if ! unit_is_masked "$MULTICA_DAEMON_Z_UNIT"; then
  echo "expected masked unit before render-path check" >&2; exit 1
fi
# guarded render helper must leave the mask symlink intact
render_lane_daemon_unit "$REPO_ROOT/deploy/dsh-z/units/multica-daemon-z.service" "$MULTICA_DAEMON_Z_UNIT" \
  "LANE_HOME=$LANE_HOME" "RELEASE_DIR=$LANE_ROOT/multica-be" "DAEMON_ENV=$LANE_ROOT/data/multica-daemon-z.env"
test -L "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
test "$(readlink -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT")" = "/dev/null"
# deploy.sh-style inline guard must also not overwrite a masked unit
if unit_is_masked "$MULTICA_DAEMON_Z_UNIT"; then
  : # skipped, as deploy.sh does
elif ! daemon_enabled; then
  :
else
  echo "masked unit should not be treated as managed" >&2; exit 1
fi
test "$(readlink -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT")" = "/dev/null"

# Case 3: enabled keeps today's behavior (idle stale daemon -> restart).
: > "$calls"
rm -f "$(daemon_refresh_pending_file)"
rm -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
export MULTICA_Z_DAEMON_ENABLED=1
json_state running "${OTHER_SHA:0:9}" 0 > "$state"
export FAKE_HEALTH_AFTER_RESTART="$(json_state running "${TARGET_SHA:0:9}" 0)"
refresh_lane_daemon_after_deploy "$TARGET_SHA"
assert_restarted
test ! -f "$(daemon_refresh_pending_file)"

# Case 4: enable_restart_lane_daemon_unit (default disabled) -> no enable/restart.
: > "$calls"
rm -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
unset MULTICA_Z_DAEMON_ENABLED
test ! -e "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
enable_restart_lane_daemon_unit "$MULTICA_DAEMON_Z_UNIT"
if grep -q 'systemctl --user enable' "$calls"; then
  echo "expected no daemon enable, got:" >&2; cat "$calls" >&2; exit 1
fi
if grep -q 'systemctl --user restart multica-daemon-z.service' "$calls"; then
  echo "expected no daemon restart, got:" >&2; cat "$calls" >&2; exit 1
fi

# Case 5: masked -> no enable/restart, mask stays /dev/null.
: > "$calls"
ln -sfn /dev/null "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
export MULTICA_Z_DAEMON_ENABLED=1
enable_restart_lane_daemon_unit "$MULTICA_DAEMON_Z_UNIT"
if grep -q 'systemctl --user enable' "$calls"; then
  echo "expected no daemon enable on masked unit, got:" >&2; cat "$calls" >&2; exit 1
fi
if grep -q 'systemctl --user restart multica-daemon-z.service' "$calls"; then
  echo "expected no daemon restart on masked unit, got:" >&2; cat "$calls" >&2; exit 1
fi
test -L "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
test "$(readlink -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT")" = "/dev/null"

# Case 6: enabled -> both enable and restart happen.
: > "$calls"
rm -f "$UNIT_DIR/$MULTICA_DAEMON_Z_UNIT"
export MULTICA_Z_DAEMON_ENABLED=1
enable_restart_lane_daemon_unit "$MULTICA_DAEMON_Z_UNIT"
if ! grep -q 'systemctl --user enable' "$calls"; then
  echo "expected daemon enable, got:" >&2; cat "$calls" >&2; exit 1
fi
if ! grep -q 'systemctl --user restart multica-daemon-z.service' "$calls"; then
  echo "expected daemon restart, got:" >&2; cat "$calls" >&2; exit 1
fi

printf 'autodeploy daemon disabled/masked tests passed\n'
