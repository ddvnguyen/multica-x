#!/usr/bin/env bash
# Komodo entry point for a fleet daemon rollout (M-1288). Runs on the build
# host (server-00): gate the commit, build `multica` once per arch, roll it
# out to ddv-server (blue-green dsh generation + main daemon), mi12s-server-02
# and flip5-server-03, then verify live versions and runtime heartbeats.
#   komodo-deploy-daemons.sh <commit> [dry_run] [hosts] [--force]
# dry_run is 1 unless 0. hosts is `all` (default) or a comma-separated subset
# of ddv-server,mi12s-server-02,flip5-server-03. --force skips the drain wait
# on single-daemon hosts (the dsh generation rollout always retires the
# predecessor gracefully).
set -euo pipefail

REPO="${MULTICA_REPO:-ddvnguyen/multica-x}"
ALL_HOSTS="ddv-server,mi12s-server-02,flip5-server-03"
REMOTE_BIN="${MULTICA_REMOTE_BIN:-/usr/local/bin/multica}"
MI12S_HOST="${MULTICA_MI12S_HOST:-mi12s-server-02}"
FLIP5_HOST="${MULTICA_FLIP5_HOST:-flip5-server-03}"
MI12S_RESTART_CMD="${MULTICA_MI12S_RESTART_CMD:-sudo -n sv -w 60 restart multica}"
FLIP5_PRIV="${MULTICA_FLIP5_PRIV:-sudo -n -u multica}"
FLIP5_RESTART_CMD="${MULTICA_FLIP5_RESTART_CMD:-sv restart multica}"
# flip5's drain file is 0600 for the daemon user and sudo is unusable over SSH
# (nosuid), so it is read by logging in as that user. ddv still swaps the binary.
FLIP5_DRAIN_SSH="${MULTICA_FLIP5_DRAIN_SSH:-multica@${FLIP5_HOST#*@}}"
FLIP5_DRAIN_PATH="${MULTICA_FLIP5_DRAIN_PATH:-/mnt/workspace/mmx/home/.multica/profiles/z/daemon-drain.json}"
REMOTE_DRAIN_JSON=""
MULTICA_CLI_BIN="${MULTICA_CLI_BIN:-multica}"
DRAIN_SECONDS="${MULTICA_DRAIN_SECONDS:-1800}"
WAIT_SECONDS="${MULTICA_WAIT_SECONDS:-120}"
VERIFY_SECONDS="${MULTICA_VERIFY_SECONDS:-180}"
FORCE=0

log() { echo "[komodo-daemons] $*"; }
die() { log "ERROR: $*" >&2; exit 1; }

positional=()
for arg in "$@"; do
  case "$arg" in
    --force) FORCE=1 ;;
    -*) die "unknown option: $arg (usage: komodo-deploy-daemons.sh <40-char commit> [dry_run 1|0] [hosts] [--force])" ;;
    *) positional+=("$arg") ;;
  esac
done
SHA=${positional[0]:-}
[[ "$SHA" =~ ^[0-9a-f]{40}$ ]] || die "usage: komodo-deploy-daemons.sh <40-char commit> [dry_run 1|0] [hosts] [--force]"
case "${positional[1]:-1}" in 1|true) DRY=1 ;; 0|false) DRY=0 ;; *) die "dry_run must be 1 or 0" ;; esac
HOSTS_ARG=${positional[2]:-all}
if [[ "$HOSTS_ARG" == all ]]; then HOSTS="$ALL_HOSTS"; else HOSTS="$HOSTS_ARG"; fi
[[ "$HOSTS_ARG" =~ ^[a-z0-9,-]+$ ]] || die "invalid hosts value: $HOSTS_ARG"
declare -A WANT=()
IFS=',' read -r -a host_list <<<"$HOSTS"
[[ ${#host_list[@]} -gt 0 ]] || die "hosts list is empty"
for h in "${host_list[@]}"; do
  case "$h" in
    ddv-server|mi12s-server-02|flip5-server-03) WANT["$h"]=1 ;;
    *) die "unknown host: $h (allowed: all or comma-separated ddv-server,mi12s-server-02,flip5-server-03)" ;;
  esac
done

cd "$(dirname "$0")/.."
# A Komodo terminal is not a login session.
export PATH="$HOME/.local/bin:$PATH"
command -v go >/dev/null || export PATH="$PATH:${MULTICA_GO_BIN_DIR:-/mnt/workspace/toolchain/go/bin}"
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
export TMPDIR=${MULTICA_KOMODO_TMPDIR:-/mnt/workspace/tmp/multica-komodo-deploy}
mkdir -p "$TMPDIR"
TMPDIR="$(cd "$TMPDIR" && pwd)"
for tool in git gh jq node ssh scp curl flock; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done
if [[ "$DRY" = 0 ]]; then
  for tool in go; do
    command -v "$tool" >/dev/null || die "$tool is not on PATH"
  done
  command -v "$MULTICA_CLI_BIN" >/dev/null || die "$MULTICA_CLI_BIN CLI is required to verify runtime heartbeats"
fi
exec 8>"$TMPDIR/daemons.lock"
flock -n 8 || die "another Komodo daemon rollout is running"

git fetch -q origin multica-moct
git merge-base --is-ancestor "$SHA" origin/multica-moct || die "$SHA is not on multica-moct"
bash scripts/ci-green-run.sh "$REPO" CI multica-moct "$SHA"
TAG=$(node scripts/mmx-version.mjs --commit "$SHA")
[[ -n "$TAG" ]] || die "could not compute the version tag for $SHA"
export GOCACHE=${GOCACHE:-/mnt/workspace/cache/go-build}
export GOMODCACHE=${GOMODCACHE:-/mnt/workspace/cache/go-mod}
export npm_config_cache=${npm_config_cache:-/mnt/workspace/cache/npm}
export BUN_INSTALL_CACHE_DIR=${BUN_INSTALL_CACHE_DIR:-/mnt/workspace/cache/bun}

DDV_DRAIN_FILE="${MULTICA_DDV_DRAIN_FILE:-$HOME/.multica/daemon-drain.json}"
# Own path: komodo-deploy-server01.sh shares TMPDIR, builds from $TMPDIR/src and
# holds a different lock, so a shared name would let either delete the other's tree.
SRC_DIR="$TMPDIR/daemons-src"
BUILD_DIR="$TMPDIR/bin"
AMD64_BIN="$BUILD_DIR/linux-amd64/multica"
ARM64_BIN="$BUILD_DIR/linux-arm64/multica"

json_field() { # $1 = flat JSON text, $2 = key (string or number)
  local text="$1" key="$2" out
  out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n 1)"
  if [[ -z "$out" ]]; then
    out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1)"
  fi
  [[ -n "$out" ]] && printf '%s' "$out"
}

runtime_name_for() {
  case "$1" in
    ddv-server) printf '%s' "${MULTICA_RUNTIME_NAME_DDV:-00-ddv-server}" ;;
    mi12s-server-02) printf '%s' "${MULTICA_RUNTIME_NAME_MI12S:-02-xiaomi12s-server}" ;;
    flip5-server-03) printf '%s' "${MULTICA_RUNTIME_NAME_FLIP5:-03-flip5-server}" ;;
    *) printf '%s' "$1" ;;
  esac
}

# --- read-only probes ------------------------------------------------------

probe_ddv() {
  local bin="$HOME/.local/bin/multica" ver body port health active cli line
  ver="$("$bin" --version 2>/dev/null | head -n 1 | awk '{print $2}' || true)"
  body="$(cat "$DDV_DRAIN_FILE" 2>/dev/null || true)"
  port="$(json_field "$body" port || true)"
  active="?"
  cli="?"
  if [[ -n "$port" ]]; then
    health="$(curl -fsS --max-time 5 "http://127.0.0.1:$port/health" 2>/dev/null || true)"
    active="$(json_field "$health" active_task_count || true)"; active="${active:--}"
    cli="$(json_field "$health" cli_version || true)"; cli="${cli:--}"
  fi
  log "ddv-server: main version=${ver:-missing} active=$active cli=$cli"
  log "ddv-server: dsh generations:"
  while IFS= read -r line; do
    [[ -n "$line" ]] && log "  $line"
  done < <(bash scripts/dsh-runtime-ctl.sh status 2>/dev/null || true)
}

# --- remote script ---------------------------------------------------------
# One self-contained script streamed over SSH stdin. Target hosts (phone
# servers) have no jq and no go, so every JSON field is read with sed/awk.
write_remote_script() { # $1 mode, $2 restart cmd, $3 privilege prefix, $4 drain file hint
  local f="$TMPDIR/remote-$1.sh"
  : > "$f"
  chmod 600 "$f" # may carry a drain token
  {
    printf 'DRAIN_JSON=%q\n' "$REMOTE_DRAIN_JSON"
    printf 'MODE=%q\n' "$1"
    printf 'TAG=%q\n' "$TAG"
    printf 'SHA=%q\n' "$SHA"
    printf 'BIN=%q\n' "$REMOTE_BIN"
    printf 'FORCE=%q\n' "$FORCE"
    printf 'DRAIN_SECONDS=%q\n' "$DRAIN_SECONDS"
    printf 'WAIT_SECONDS=%q\n' "$WAIT_SECONDS"
    printf 'RESTART_CMD=%q\n' "$2"
    printf 'PRIV=%q\n' "$3"
    printf 'DRAIN_FILE_HINT=%q\n' "$4"
    cat <<'REMOTE'
set -euo pipefail
log() { printf '[remote] %s\n' "$*"; }
die() { printf '[remote] ERROR: %s\n' "$*" >&2; exit 1; }
json_field() {
  local text="$1" key="$2" out
  out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n 1)"
  if [ -z "$out" ]; then
    out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1)"
  fi
  [ -n "$out" ] && printf '%s' "$out"
}
PRIV_ARR=()
if [ -n "${PRIV:-}" ]; then read -r -a PRIV_ARR <<<"$PRIV"; fi
# Prefer the drain file whose port answers: hosts keep stale files from earlier
# daemon homes/profiles.
drain_json() {
  local c body first=""
  if [ -n "${DRAIN_JSON:-}" ]; then printf '%s' "$DRAIN_JSON"; return 0; fi
  for c in "${DRAIN_FILE_HINT:-}" "$HOME/.multica/daemon-drain.json" "$HOME/.multica/profiles/z/daemon-drain.json" /mnt/workspace/mmx/home/.multica/profiles/z/daemon-drain.json /mnt/workspace/mmx/home/.multica/daemon-drain.json; do
    [ -n "$c" ] || continue
    if [ -r "$c" ]; then body="$(cat "$c")"
    elif [ "${#PRIV_ARR[@]}" -gt 0 ] && "${PRIV_ARR[@]}" test -r "$c" 2>/dev/null; then body="$("${PRIV_ARR[@]}" cat "$c")"
    else continue
    fi
    if health_json "$(json_field "$body" port || true)" >/dev/null; then printf '%s' "$body"; return 0; fi
    [ -n "$first" ] || first="$body"
  done
  [ -n "$first" ] && printf '%s' "$first"
}
health_json() {
  local port="$1"
  [ -n "$port" ] || return 1
  curl -fsS --max-time 5 "http://127.0.0.1:$port/health" 2>/dev/null
}
live_version() { "$BIN" --version 2>/dev/null | head -n 1 | awk '{print $2}'; }
wait_health_tag() {
  local seconds="$1"
  local deadline=$((SECONDS + seconds)) body port health cli
  while :; do
    body="$(drain_json 2>/dev/null || true)"
    port="$(json_field "$body" port || true)"
    if [ -n "$port" ]; then
      health="$(health_json "$port" || true)"
      cli="$(json_field "$health" cli_version || true)"
      if [ "$cli" = "$TAG" ]; then log "healthy cli_version=$cli"; return 0; fi
    fi
    (( SECONDS < deadline )) || return 1
    sleep 2
  done
}
if [ "$MODE" = probe ]; then
  ver="$(live_version || true)"
  body="$(drain_json 2>/dev/null || true)"
  port="$(json_field "$body" port || true)"
  active="?"
  cli="?"
  if [ -n "$port" ]; then
    health="$(health_json "$port" || true)"
    active="$(json_field "$health" active_task_count || true)"; active="${active:--}"
    cli="$(json_field "$health" cli_version || true)"; cli="${cli:--}"
  fi
  writable=no
  [ -w "$(dirname "$BIN")" ] && writable=yes
  printf 'version=%s port=%s active=%s cli=%s writable=%s\n' "${ver:-missing}" "${port:--}" "$active" "$cli" "$writable"
  exit 0
fi
[ -f "${BIN}.new" ] || die "staged binary ${BIN}.new missing"
if [ "$MODE" = rollout-systemd ]; then
  body="$(drain_json 2>/dev/null || true)"
  port="$(json_field "$body" port || true)"
  token="$(json_field "$body" token || true)"
  if [ "$FORCE" = 1 ]; then
    log "force: skipping drain wait"
  else
    [ -n "$port" ] && [ -n "$token" ] || die "no drain credential readable; refusing to restart without drain (pass --force to override)"
    ttl=$((DRAIN_SECONDS + 10))
    resp="$(curl -fsS --max-time 10 -X POST -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
      -d "{\"actor\":\"komodo-daemon-rollout\",\"unit\":\"multica-daemon\",\"force\":false,\"timeout_seconds\":$ttl}" \
      "http://127.0.0.1:$port/drain/begin" 2>/dev/null || true)"
    lease="$(json_field "$resp" token || true)"
    [ -n "$lease" ] || die "drain/begin failed: ${resp:-no-response}"
    deadline=$((SECONDS + DRAIN_SECONDS))
    while :; do
      st="$(curl -fsS --max-time 10 -X POST -H "Authorization: Bearer $token" -H "X-Multica-Drain-Token: $lease" \
        "http://127.0.0.1:$port/drain/status" 2>/dev/null || true)"
      case "$(json_field "$st" status || true)" in
        drained) log "drained"; break ;;
        draining) ;;
        *) die "drain lease lost or ended: ${st:-no-response}" ;;
      esac
      (( SECONDS < deadline )) || die "drain timed out after ${DRAIN_SECONDS}s with active tasks; pass --force to restart anyway"
      sleep 2
    done
  fi
  chmod 0755 "${BIN}.new"
  cp -p "$BIN" "${BIN}.bak" 2>/dev/null || cp "$BIN" "${BIN}.bak"
  mv -f "${BIN}.new" "$BIN"
  log "swapped $BIN (backup ${BIN}.bak)"
  bash -c "$RESTART_CMD"
  wait_health_tag "$WAIT_SECONDS" || die "daemon did not report cli_version=$TAG within ${WAIT_SECONDS}s"
elif [ "$MODE" = rollout-runit ]; then
  body="$(drain_json 2>/dev/null || true)"
  port="$(json_field "$body" port || true)"
  token="$(json_field "$body" token || true)"
  if [ "$FORCE" != 1 ]; then
    [ -n "$port" ] && [ -n "$token" ] || die "no drain credential readable; refusing to swap/restart without drain (pass --force to override)"
  fi
  chmod 0755 "${BIN}.new"
  cp -p "$BIN" "${BIN}.bak" 2>/dev/null || cp "$BIN" "${BIN}.bak"
  mv -f "${BIN}.new" "$BIN"
  log "swapped $BIN (backup ${BIN}.bak)"
  if [ "$FORCE" = 1 ]; then
    log "force: restarting via configured command"
    bash -c "$RESTART_CMD"
    wait_secs="$WAIT_SECONDS"
  else
    resp="$(curl -sS --max-time 10 -X POST -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
      -d '{"actor":"komodo-daemon-rollout","unit":"multica"}' -w $'\n%{http_code}' \
      "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
    code="$(printf '%s' "$resp" | tail -n 1)"
    if [ "$code" = 200 ]; then
      log "retire accepted; waiting for supervisor restart"
    else
      cp -p "${BIN}.bak" "$BIN" 2>/dev/null || cp "${BIN}.bak" "$BIN"
      die "/drain/retire returned HTTP ${code:-none}; restored previous binary; no restart issued"
    fi
    wait_secs=$((DRAIN_SECONDS + WAIT_SECONDS))
  fi
  wait_health_tag "$wait_secs" || die "daemon did not report cli_version=$TAG within ${wait_secs}s"
else
  die "unknown mode: $MODE"
fi
ver="$(live_version || true)"
[ "$ver" = "$TAG" ] || die "live binary version ${ver:-missing} != $TAG"
log "rollout complete: version=$ver"
REMOTE
  } > "$f"
  printf '%s' "$f"
}

probe_remote() { # $1 host
  local script
  script="$(write_remote_script probe "" "" "")"
  ssh -o BatchMode=yes "$1" 'bash -s' < "$script"
}

rollout_remote() { # $1 host, $2 mode, $3 restart cmd, $4 priv, $5 drain hint
  local script
  script="$(write_remote_script "$2" "$3" "$4" "$5")"
  ssh -o BatchMode=yes "$1" 'bash -s' < "$script"
}

load_flip5_drain() {
  REMOTE_DRAIN_JSON="$(ssh -n -o BatchMode=yes "$FLIP5_DRAIN_SSH" "cat $FLIP5_DRAIN_PATH")" \
    || die "flip5-server-03: cannot read the drain file as $FLIP5_DRAIN_SSH"
}

# --- local ddv-server helpers ---------------------------------------------

dsh_next_gen() {
  local out max=0 n
  out="$(bash scripts/dsh-runtime-ctl.sh status 2>/dev/null || true)"
  while IFS= read -r line; do
    n="$(printf '%s' "$line" | awk '$1 == "gen" {print $2}')"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    if (( n > max )); then max=$n; fi
  done <<<"$out"
  printf '%s' $(( max + 1 ))
}

drain_ddv_main() {
  local body port token ttl resp lease deadline st
  if [[ "$FORCE" = 1 ]]; then
    log "ddv-server main: force, skipping drain wait"
    return 0
  fi
  body="$(cat "$DDV_DRAIN_FILE" 2>/dev/null || true)"
  port="$(json_field "$body" port || true)"
  token="$(json_field "$body" token || true)"
  if [[ -z "$port" || -z "$token" ]]; then
    die "ddv-server main: no drain credential at $DDV_DRAIN_FILE; refusing to restart without drain (pass --force to override)"
  fi
  ttl=$(( DRAIN_SECONDS + 10 ))
  resp="$(curl -fsS --max-time 10 -X POST -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"komodo-daemon-rollout\",\"unit\":\"multica-daemon.service\",\"force\":false,\"timeout_seconds\":$ttl}" \
    "http://127.0.0.1:$port/drain/begin" 2>/dev/null || true)"
  lease="$(json_field "$resp" token || true)"
  [[ -n "$lease" ]] || die "ddv-server main: /drain/begin failed: ${resp:-no-response}"
  deadline=$(( SECONDS + DRAIN_SECONDS ))
  while :; do
    st="$(curl -fsS --max-time 10 -X POST -H "Authorization: Bearer $token" -H "X-Multica-Drain-Token: $lease" \
      "http://127.0.0.1:$port/drain/status" 2>/dev/null || true)"
    case "$(json_field "$st" status || true)" in
      drained) log "ddv-server main: drained"; return 0 ;;
      draining) ;;
      *) die "ddv-server main: drain lease lost or ended: ${st:-no-response}" ;;
    esac
    (( SECONDS < deadline )) || die "ddv-server main: drain timed out after ${DRAIN_SECONDS}s; pass --force to restart anyway"
    sleep 2
  done
}

wait_ddv_main_health() {
  local deadline=$(( SECONDS + WAIT_SECONDS )) body port health cli
  while :; do
    body="$(cat "$DDV_DRAIN_FILE" 2>/dev/null || true)"
    port="$(json_field "$body" port || true)"
    if [[ -n "$port" ]]; then
      health="$(curl -fsS --max-time 5 "http://127.0.0.1:$port/health" 2>/dev/null || true)"
      cli="$(json_field "$health" cli_version || true)"
      if [[ "$cli" == "$TAG" ]]; then
        log "ddv-server main: healthy cli_version=$cli"
        return 0
      fi
    fi
    (( SECONDS < deadline )) || die "ddv-server main: did not report cli_version=$TAG within ${WAIT_SECONDS}s"
    sleep 2
  done
}

rollout_ddv() {
  local next from_main=() bin="$HOME/.local/bin/multica"
  next="$(dsh_next_gen)"
  if [[ "$next" -eq 1 ]]; then from_main=(--from-main); fi
  log "ddv-server: dsh rollout gen $next (sha=$SHA)"
  # Do not leak the deploy shell's cache/TMPDIR exports into the generation:
  # dsh-runtime-ctl prefers caller values over the predecessor's env file.
  env -u TMPDIR -u GOCACHE -u GOMODCACHE -u npm_config_cache -u BUN_INSTALL_CACHE_DIR \
    bash scripts/dsh-runtime-ctl.sh rollout "$next" --binary "$AMD64_BIN" --sha "$SHA" \
    --wait-seconds "$WAIT_SECONDS" --drain-seconds "$DRAIN_SECONDS" ${from_main[@]+"${from_main[@]}"}
  log "ddv-server: updating main daemon binary $bin"
  drain_ddv_main
  mkdir -p "$(dirname "$bin")"
  if [[ -f "$bin" ]]; then
    cp -p "$bin" "$bin.bak" 2>/dev/null || cp "$bin" "$bin.bak"
  fi
  install -m 755 "$AMD64_BIN" "$bin.new"
  mv -f "$bin.new" "$bin"
  log "ddv-server: swapped $bin (backup $bin.bak)"
  systemctl --user restart multica-daemon.service
  wait_ddv_main_health
}

# --- build -----------------------------------------------------------------

build_arch() { # $1 arch (amd64|arm64), $2 output path
  local arch="$1" out="$2" build_date="$3"
  mkdir -p "$(dirname "$out")"
  ( cd "$SRC_DIR/server" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
    go build -ldflags "-s -w -X main.version=$TAG -X main.commit=$SHA -X main.date=$build_date" \
    -o "$out" ./cmd/multica )
  log "built linux/$arch: $out ($TAG @ $SHA)"
}

# --- runtime heartbeat verification ---------------------------------------

verify_runtimes_once() {
  local json host name count bad failed=0
  json="$("$MULTICA_CLI_BIN" runtime list --output json)" || return 1
  for host in "${host_list[@]}"; do
    name="$(runtime_name_for "$host")"
    count="$(printf '%s' "$json" | jq -r --arg n "$name" '[.[] | select(.status == "online" and .custom_name == $n)] | length')"
    bad="$(printf '%s' "$json" | jq -r --arg n "$name" --arg tag "$TAG" \
      '[.[] | select(.status == "online" and .custom_name == $n and (.metadata.cli_version // "") != $tag)] | length')"
    if [[ "$count" -lt 1 ]]; then
      log "runtime verify FAIL: no online runtime named $name for $host"
      failed=1
    elif [[ "$bad" != 0 ]]; then
      log "runtime verify FAIL: $bad online runtime(s) on $host ($name) do not report $TAG:"
      printf '%s' "$json" | jq -r --arg n "$name" --arg host "$host" \
        '.[] | select(.status == "online" and .custom_name == $n) | "  \($host) \(.name): \(.metadata.cli_version // "?")"'
      failed=1
    else
      log "runtime verify OK: $count online runtime(s) on $host ($name) report $TAG"
    fi
  done
  return "$failed"
}

verify_runtimes() {
  local deadline=$(( SECONDS + VERIFY_SECONDS ))
  while :; do
    if verify_runtimes_once; then return 0; fi
    (( SECONDS < deadline )) || die "runtime heartbeats did not converge to $TAG within ${VERIFY_SECONDS}s"
    sleep 5
  done
}

print_runtime_versions() {
  local json host name
  if ! command -v "$MULTICA_CLI_BIN" >/dev/null 2>&1; then
    log "runtime heartbeat: $MULTICA_CLI_BIN not found; skipping read-only runtime listing"
    return 0
  fi
  json="$("$MULTICA_CLI_BIN" runtime list --output json 2>/dev/null || true)"
  if [[ -z "$json" ]]; then
    log "runtime heartbeat: runtime list unavailable; skipping"
    return 0
  fi
  for host in "${host_list[@]}"; do
    name="$(runtime_name_for "$host")"
    log "runtime heartbeat ($host / $name):"
    printf '%s' "$json" | jq -r --arg n "$name" --arg host "$host" \
      '.[] | select(.status == "online" and .custom_name == $n) | "  \($host) \(.name): \(.metadata.cli_version // "?")"' \
      | while IFS= read -r line; do log "$line"; done || true
  done
}

# --- main ------------------------------------------------------------------

log "commit=$SHA tag=$TAG hosts=$HOSTS dry_run=$DRY force=$FORCE"

if [[ "$DRY" = 1 ]]; then
  if [[ -n "${WANT[ddv-server]:-}" ]]; then probe_ddv; fi
  if [[ -n "${WANT[mi12s-server-02]:-}" ]]; then
    out="$(probe_remote "$MI12S_HOST")" || die "mi12s-server-02: probe failed (ssh $MI12S_HOST)"
    log "mi12s-server-02: $out"
  fi
  if [[ -n "${WANT[flip5-server-03]:-}" ]]; then
    load_flip5_drain
    out="$(probe_remote "$FLIP5_HOST")" || die "flip5-server-03: probe failed (ssh $FLIP5_HOST)"
    REMOTE_DRAIN_JSON=""
    log "flip5-server-03: $out"
  fi
  print_runtime_versions
  log "dry run: nothing changed; re-run with dry_run 0 to build and roll out"
  exit 0
fi

BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
git worktree remove --force "$SRC_DIR" 2>/dev/null || true
git worktree add -q --detach "$SRC_DIR" "$SHA"
trap 'git worktree remove --force "$SRC_DIR" 2>/dev/null || true' EXIT
if [[ -n "${WANT[ddv-server]:-}" ]]; then build_arch amd64 "$AMD64_BIN" "$BUILD_DATE"; fi
if [[ -n "${WANT[mi12s-server-02]:-}" || -n "${WANT[flip5-server-03]:-}" ]]; then
  build_arch arm64 "$ARM64_BIN" "$BUILD_DATE"
fi

if [[ -n "${WANT[ddv-server]:-}" ]]; then
  rollout_ddv
fi

if [[ -n "${WANT[mi12s-server-02]:-}" ]]; then
  log "mi12s-server-02: staging arm64 binary at ${REMOTE_BIN}.new"
  scp -q "$ARM64_BIN" "$MI12S_HOST:${REMOTE_BIN}.new"
  rollout_remote "$MI12S_HOST" rollout-systemd "$MI12S_RESTART_CMD" "" "" \
    || die "mi12s-server-02 rollout failed (backup at ${REMOTE_BIN}.bak)"
  log "mi12s-server-02: rollout complete"
fi

if [[ -n "${WANT[flip5-server-03]:-}" ]]; then
  [[ "$FORCE" = 1 ]] || load_flip5_drain
  log "flip5-server-03: staging arm64 binary at ${REMOTE_BIN}.new"
  scp -q "$ARM64_BIN" "$FLIP5_HOST:${REMOTE_BIN}.new"
  if [[ "$FORCE" = 1 ]]; then
    flip5_restart="$FLIP5_PRIV $FLIP5_RESTART_CMD"
  else
    flip5_restart="$FLIP5_RESTART_CMD"
  fi
  rollout_remote "$FLIP5_HOST" rollout-runit "$flip5_restart" "$FLIP5_PRIV" "" \
    || die "flip5-server-03 rollout failed (backup at ${REMOTE_BIN}.bak)"
  log "flip5-server-03: rollout complete"
fi

verify_runtimes
log "done: $TAG rolled out to $HOSTS (sha $SHA)"
