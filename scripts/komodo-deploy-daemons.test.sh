#!/usr/bin/env bash
# komodo-deploy-daemons tests (M-1288, M-1310): dry-run validates SHA/CI and
# probes every host without mutating anything; dry_run=0 builds one binary per
# arch and drives generational blue-green rollouts via multica-daemon-ctl.sh
# across ddv-server (dsh + main, systemd), mi12s-server-02 (main, runit) and
# flip5-server-03 (main, runit), with zero blocking /drain/begin or raw restart.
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

printf '#!/usr/bin/env bash\necho "multica 0.0.0-old (commit: old, built: old)"\n' > "$HOME_DIR/.local/bin/multica"
chmod +x "$HOME_DIR/.local/bin/multica"
printf '{"port":29990,"token":"ddv-tok"}\n' > "$HOME_DIR/.multica/daemon-drain.json"
printf '{"token":"mul_fake"}\n' > "$HOME_DIR/.multica/config.json"

export HOME="$HOME_DIR"
export DSH_RUNTIME_ROOT="$SANDBOX/dsh-runtime"
export MAIN_RUNTIME_ROOT="$SANDBOX/main-runtime"
export SYSTEMD_USER_DIR="$SANDBOX/systemd-user"
mkdir -p "$DSH_RUNTIME_ROOT/gens/1" "$MAIN_RUNTIME_ROOT/gens/1"
printf '{"port":29997,"token":"tok-gen1","instance_id":"inst-1","daemon_id":"did","generation":"1"}\n' \
  > "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf 'CUSTOM_INHERITED=keep-me\nMULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces\nTMPDIR=/old/tmp\nPATH=/old/bin:/usr/bin\n' \
  > "$DSH_RUNTIME_ROOT/gens/1/env"
printf '{"port":30001,"token":"tok-main1","instance_id":"main-inst-1","daemon_id":"did","generation":"1"}\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json"
printf 'MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh\nMULTICA_WORKSPACES_ROOT=/mnt/workspace/multica_workspaces\nTMPDIR=/old/tmp\nPATH=/old/bin:/usr/bin\n' \
  > "$MAIN_RUNTIME_ROOT/gens/1/env"

export MULTICA_REMOTE_BIN="$SANDBOX/remote/multica"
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
if ! command -v jq >/dev/null 2>&1; then
  cat > "$STUB_BIN/jq" <<'EOF'
#!/usr/bin/env bash
exec node -e '
const args = process.argv.slice(2);
const fs = require("fs");
let raw = fs.readFileSync(0, "utf8").trim();
if (!raw) process.exit(0);
let data;
try { data = JSON.parse(raw); } catch { process.exit(0); }
const expr = args[args.length - 1] || "";
const argVal = (name) => {
  const i = args.indexOf("--arg");
  for (let j = 0; j < args.length - 2; j++) {
    if (args[j] === "--arg" && args[j + 1] === name) return args[j + 2];
  }
  return "";
};
const n = argVal("n"), tag = argVal("tag"), host = argVal("host"), sha = argVal("sha");
if (expr.includes("headSha == $sha")) {
  console.log(data.filter(x => x.headSha === sha).length);
} else if (expr.includes("select(.status == \"online\" and .custom_name == $n and")) {
  console.log(data.filter(x => x.status === "online" && x.custom_name === n && ((x.metadata && x.metadata.cli_version) || "") !== tag).length);
} else if (expr.includes("| length")) {
  console.log(data.filter(x => x.status === "online" && x.custom_name === n).length);
} else if (expr.includes("metadata.cli_version")) {
  for (const x of data.filter(x => x.status === "online" && x.custom_name === n)) {
    console.log(`  ${host} ${x.name}: ${(x.metadata && x.metadata.cli_version) || "?"}`);
  }
}
' -- "$@"
EOF
  chmod +x "$STUB_BIN/jq"
fi
cat > "$STUB_BIN/node" <<'EOF'
#!/usr/bin/env bash
printf 'node %s\n' "$*" >> "$STUB_LOG"
if [[ "$*" == *mmx-version.mjs* ]]; then printf '%s\n' "$TEST_TAG"; exit 0; fi
if [[ "${1:-}" == "-e" ]]; then exec /usr/bin/node "$@"; fi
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
orig_args="$*"
host=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -n) shift ;;
    -o) shift 2 ;;
    *) if [[ -z "$host" ]]; then host="$1"; fi; shift ;;
  esac
done
if [[ "$host" == multica@* && " $orig_args " == *" -n "* ]]; then printf '{"port":29996,"token":"tok-flip"}\n'; exit 0; fi
if [[ "$orig_args" == *"mkdir -p"* ]]; then exit 0; fi
host_key="${host#*@}"
cat > "$STUB_STATE/remote-$host_key.sh"
if grep -q '^MODE=probe' "$STUB_STATE/remote-$host_key.sh"; then
  if [[ "${TEST_PROBE_FAIL_HOST:-}" == "$host_key" ]]; then exit 1; fi
  printf 'version=old port=29999 active=0 cli=old writable=yes\n'
  exit 0
fi
if [[ "${TEST_FAIL_HOST:-}" == "$host_key" ]]; then exit 1; fi
printf '[remote] rollout complete: tag=%s\n' "$TEST_TAG"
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
  *"start multica-daemon-gen@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-gen@\([0-9]*\)\.service.*/\1/p')"
    port=$((30000 + gen))
    mkdir -p "$MAIN_RUNTIME_ROOT/gens/$gen"
    printf '{"port":%s,"token":"tok-main%s","instance_id":"main-inst-%s","daemon_id":"did","generation":"%s"}\n' \
      "$port" "$gen" "$gen" "$gen" > "$MAIN_RUNTIME_ROOT/gens/$gen/daemon-drain.json"
    : > "$STUB_STATE/main_gen${gen}_active"; exit 0 ;;
  *"is-active multica-daemon-dsh@1.service"*)
    if [[ -e "$STUB_STATE/retired1" ]]; then echo inactive; exit 3; fi
    if [[ -e "$DSH_RUNTIME_ROOT/gens/1/daemon-drain.json" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-dsh@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-dsh@\([0-9]*\)\.service.*/\1/p')"
    if [[ -e "$STUB_STATE/retired${gen}" ]]; then echo inactive; exit 3; fi
    if [[ -e "$STUB_STATE/gen${gen}_active" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-gen@1.service"*)
    if [[ -e "$STUB_STATE/main_retired1" ]]; then echo inactive; exit 3; fi
    if [[ -e "$MAIN_RUNTIME_ROOT/gens/1/daemon-drain.json" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *"is-active multica-daemon-gen@"*)
    gen="$(printf '%s' "$*" | sed -n 's/.*multica-daemon-gen@\([0-9]*\)\.service.*/\1/p')"
    if [[ -e "$STUB_STATE/main_retired${gen}" ]]; then echo inactive; exit 3; fi
    if [[ -e "$STUB_STATE/main_gen${gen}_active" ]]; then echo active; exit 0; fi
    echo inactive; exit 3 ;;
  *is-active*) echo inactive; exit 3 ;;
  *) exit 0 ;;
esac
EOF
cat > "$STUB_BIN/curl" <<'EOF'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >> "$STUB_LOG"
url="${@: -1}"
case "$url" in
  http://127.0.0.1:29990/health)
    printf '{"status":"running","active_task_count":0,"cli_version":"old-cli"}\n'; exit 0 ;;
  http://127.0.0.1:29997/drain/retire)
    : > "$STUB_STATE/retired1"; printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:30001/drain/retire)
    : > "$STUB_STATE/main_retired1"; printf '{"status":"draining"}\n200'; exit 0 ;;
  http://127.0.0.1:*/health)
    printf '{"status":"running"}\n'; exit 0 ;;
  *) printf 'unexpected-url:%s\n' "$url" >> "$STUB_LOG"; exit 9 ;;
esac
EOF
chmod +x "$STUB_BIN"/*
export PATH="$STUB_BIN:$PATH"
export SYSTEMCTL_BIN="$STUB_BIN/systemctl" CURL_BIN="$STUB_BIN/curl"

write_runtime_json() {
  TEST_RUNTIME_JSON_FILE="$SANDBOX/runtimes.json"
  cat > "$TEST_RUNTIME_JSON_FILE" <<EOF
[
 {"name":"Claude (ddv-server)","custom_name":"00-ddv-server","status":"online","metadata":{"cli_version":"$1"}},
 {"name":"Claude (mi12s)","custom_name":"02-xiaomi12s-server","status":"online","metadata":{"cli_version":"$1"}},
 {"name":"Claude (flip5)","custom_name":"03-flip5-server","status":"online","metadata":{"cli_version":"$1"}}
]
EOF
  export TEST_RUNTIME_JSON_FILE
}

# --- Scenario 1: invalid args fail closed ---------------------------------
for bad in "" "deadbeef" "$TEST_SHA 2" "$TEST_SHA 1 bogus-host" "$TEST_SHA 1 all --bogus"; do
  # shellcheck disable=SC2086
  if "$SCRIPT" $bad > "$SANDBOX/bad.out" 2>&1; then fail "invalid args accepted: $bad"; fi
done
[[ ! -e "$STUB_LOG" ]] || fail "invalid args ran commands"

# --- Scenario 2: dry_run=1 probes all hosts and mutates nothing -----------
write_runtime_json old-cli
"$SCRIPT" "$TEST_SHA" > "$SANDBOX/dry.out" 2>&1 || { cat "$SANDBOX/dry.out"; fail "dry run exited non-zero"; }
assert_contains "$SANDBOX/dry.out" "dry run: nothing changed"
assert_contains "$SANDBOX/dry.out" "ddv-server: main generations:"
assert_contains "$SANDBOX/dry.out" "ddv-server: dsh generations:"
assert_contains "$SANDBOX/dry.out" "mi12s-server-02: version=old"
assert_contains "$SANDBOX/dry.out" "flip5-server-03: version=old"
assert_not_contains "$STUB_LOG" "go build"
assert_not_contains "$STUB_LOG" "scp "
[[ ! -e "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dry run created dsh gens/2"
[[ ! -e "$MAIN_RUNTIME_ROOT/gens/2" ]] || fail "dry run created main gens/2"

# --- Scenario 3: dry_run=0 drives generational rollouts on all 3 hosts ----
: > "$STUB_LOG"
write_runtime_json "$TEST_TAG"
"$SCRIPT" "$TEST_SHA" 0 all > "$SANDBOX/rollout.out" 2>&1 || { cat "$SANDBOX/rollout.out"; fail "rollout exited non-zero"; }
assert_contains "$SANDBOX/rollout.out" "done: $TEST_TAG rolled out to ddv-server,mi12s-server-02,flip5-server-03"

# Built once per arch.
[[ "$(grep -c 'go build GOARCH=amd64' "$STUB_LOG")" -eq 1 ]] || fail "amd64 not built once"
[[ "$(grep -c 'go build GOARCH=arm64' "$STUB_LOG")" -eq 1 ]] || fail "arm64 not built once"

# ddv-server: BOTH dsh and main rolled out via generational ctl (NO blocking /drain/begin or restart).
[[ -d "$DSH_RUNTIME_ROOT/gens/2" ]] || fail "dsh gen2 not staged"
[[ -d "$MAIN_RUNTIME_ROOT/gens/2" ]] || fail "main gen2 not staged"
assert_contains "$DSH_RUNTIME_ROOT/gens/2/env" "CUSTOM_INHERITED=keep-me"
assert_contains "$MAIN_RUNTIME_ROOT/gens/2/env" "MULTICA_DAEMON_EXCLUDE_PROVIDERS=dsh"
assert_contains "$STUB_LOG" "29997/drain/retire"
assert_contains "$STUB_LOG" "30001/drain/retire"
assert_not_contains "$STUB_LOG" "/drain/begin"
assert_not_contains "$STUB_LOG" "systemctl --user restart multica-daemon.service"

# Remote hosts: both mi12s and flip5 use rollout-runit-gen and stage controller + binary.
assert_contains "$STUB_LOG" "scp -q scripts/multica-daemon-ctl.sh mi12s-server-02:"
assert_contains "$STUB_LOG" "scp -q scripts/multica-daemon-ctl.sh multica@flip5-server-03:"
mi_script="$STUB_STATE/remote-mi12s-server-02.sh"
flip_script="$STUB_STATE/remote-flip5-server-03.sh"
assert_contains "$mi_script" "MODE=rollout-runit-gen"
assert_not_contains "$mi_script" "rollout-systemd"
assert_not_contains "$mi_script" "/drain/begin"
assert_contains "$mi_script" "LEGACY_SVDIR=/etc/svservices"
assert_contains "$mi_script" "ENV_FILE=/mnt/workspace/mmx/home/daemon.env"
assert_contains "$mi_script" "DAEMON_ARGS=--device-name\\ mi12s-server-02\\ --max-concurrent-tasks\\ 2"
assert_contains "$mi_script" "STAGE_DIR=/mnt/workspace/tmp/multica-gen-stage"
assert_contains "$flip_script" "MODE=rollout-runit-gen"
assert_contains "$flip_script" "LEGACY_SVDIR=/var/service"
assert_contains "$flip_script" "SVDIR=/mnt/workspace/mmx/home/.multica/main-runtime/svdir"
assert_contains "$flip_script" "PRIV=''"
assert_contains "$flip_script" "RUNIT_USER=multica:ddv"
assert_contains "$flip_script" "ENV_FILE=''"
assert_contains "$flip_script" "DAEMON_HOME=/mnt/workspace/mmx/home"
assert_contains "$mi_script" "DAEMON_HOME=/mnt/workspace/mmx/home"
assert_contains "$flip_script" "DRAIN_JSON="
assert_not_contains "$REPO_ROOT/scripts/komodo-deploy-daemons.sh" ":-/tmp/"

# --- Scenario 4: deploy coupling checks -----------------------------------
assert_not_contains "$REPO_ROOT/scripts/deploy-server01.sh" "systemctl --user restart multica-daemon.service"
assert_contains "$REPO_ROOT/scripts/komodo-deploy-server01.sh" "SKIP_DAEMON_ROLLOUT"
assert_contains "$REPO_ROOT/scripts/komodo-deploy-server01.sh" "komodo-deploy-daemons.sh"
assert_contains "$REPO_ROOT/scripts/komodo-deploy-server01.sh" "daemon-parity.mjs --contains"

# --- Scenario 5: SHA not on multica-moct fails closed ---------------------
: > "$STUB_LOG"
if TEST_NOT_ANCESTOR=1 "$SCRIPT" "$TEST_SHA" 0 all > "$SANDBOX/ancestor.out" 2>&1; then
  fail "rollout passed for a SHA not on multica-moct"
fi
assert_contains "$SANDBOX/ancestor.out" "is not on multica-moct"

# --- Scenario 6: unreachable host fails dry run ---------------------------
if TEST_PROBE_FAIL_HOST=mi12s-server-02 "$SCRIPT" "$TEST_SHA" > "$SANDBOX/probe-fail.out" 2>&1; then
  fail "dry run passed despite an unreachable host"
fi
assert_contains "$SANDBOX/probe-fail.out" "mi12s-server-02: probe failed"

printf 'komodo-deploy-daemons.test.sh: PASS\n'
