#!/usr/bin/env bash
# Komodo entry point for a fleet daemon rollout (M-1288, M-1310). Runs on
# the build host (server-00): gate the commit, build `multica` once per arch,
# roll it out via generational blue-green controllers (`multica-daemon-ctl.sh`)
# to ddv-server (dsh + main, systemd), mi12s-server-02 (main, runit) and
# flip5-server-03 (main, runit), then verify live versions and runtime
# heartbeats.
#   komodo-deploy-daemons.sh <commit> [dry_run] [hosts] [--force]
# dry_run is 1 unless 0. hosts is `all` (default) or a comma-separated subset
# of ddv-server,mi12s-server-02,flip5-server-03. --force passes through to
# multica-daemon-ctl.sh (overrides concurrency cap / missing legacy drain).
set -euo pipefail

REPO="${MULTICA_REPO:-ddvnguyen/multica-x}"
ALL_HOSTS="ddv-server,mi12s-server-02,flip5-server-03"
REMOTE_BIN="${MULTICA_REMOTE_BIN:-/usr/local/bin/multica}"
MI12S_HOST="${MULTICA_MI12S_HOST:-mi12s-server-02}"
FLIP5_HOST="${MULTICA_FLIP5_HOST:-flip5-server-03}"
FLIP5_DEPLOY_SSH="${MULTICA_FLIP5_DEPLOY_SSH:-multica@${FLIP5_HOST#*@}}"
MI12S_RUNIT_HOME="${MULTICA_MI12S_RUNIT_HOME:-/mnt/workspace/mmx/home}"
MI12S_RUNIT_SVDIR="${MULTICA_MI12S_RUNIT_SVDIR:-/mnt/workspace/mmx/home/.multica/main-runtime/svdir}"
MI12S_LEGACY_SVDIR="${MULTICA_MI12S_LEGACY_SVDIR:-/etc/svservices}"
MI12S_RUNIT_PRIV="${MULTICA_MI12S_RUNIT_PRIV:-}"
MI12S_LEGACY_PRIV="${MULTICA_MI12S_LEGACY_PRIV:-sudo -n}"
MI12S_LEGACY_SERVICE="${MULTICA_MI12S_LEGACY_SERVICE:-multica}"
MI12S_RUNTIME_ROOT="${MULTICA_MI12S_RUNTIME_ROOT:-/mnt/workspace/mmx/home/.multica/main-runtime}"
MI12S_STAGE_DIR="${MULTICA_MI12S_STAGE_DIR:-/mnt/workspace/tmp/multica-gen-stage}"
MI12S_RUNIT_USER="${MULTICA_MI12S_RUNIT_USER:-ddv:ddv}"
MI12S_ENV_FILE="${MULTICA_MI12S_ENV_FILE:-/mnt/workspace/mmx/home/daemon.env}"
MI12S_DAEMON_ARGS="${MULTICA_MI12S_DAEMON_ARGS:---device-name mi12s-server-02 --max-concurrent-tasks 2}"
FLIP5_RUNIT_HOME="${MULTICA_FLIP5_RUNIT_HOME:-/mnt/workspace/mmx/home}"
FLIP5_RUNIT_SVDIR="${MULTICA_FLIP5_RUNIT_SVDIR:-/mnt/workspace/mmx/home/.multica/main-runtime/svdir}"
FLIP5_LEGACY_SVDIR="${MULTICA_FLIP5_LEGACY_SVDIR:-/var/service}"
FLIP5_PRIV="${MULTICA_FLIP5_PRIV:-}"
FLIP5_LEGACY_PRIV="${MULTICA_FLIP5_LEGACY_PRIV:-}"
FLIP5_LEGACY_SERVICE="${MULTICA_FLIP5_LEGACY_SERVICE:-multica}"
FLIP5_RUNTIME_ROOT="${MULTICA_FLIP5_RUNTIME_ROOT:-/mnt/workspace/mmx/home/.multica/main-runtime}"
FLIP5_STAGE_DIR="${MULTICA_FLIP5_STAGE_DIR:-/mnt/workspace/tmp/multica-gen-stage}"
FLIP5_RUNIT_USER="${MULTICA_FLIP5_RUNIT_USER:-multica:ddv}"
FLIP5_ENV_FILE="${MULTICA_FLIP5_ENV_FILE-}"
FLIP5_DAEMON_ARGS="${MULTICA_FLIP5_DAEMON_ARGS:---device-name flip5-server-03 --max-concurrent-tasks 9}"
# flip5's drain file is 0600 for the daemon user and sudo is unusable over SSH
# (nosuid), so ctl and drain reads run directly as multica@.
FLIP5_DRAIN_SSH="${MULTICA_FLIP5_DRAIN_SSH:-$FLIP5_DEPLOY_SSH}"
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
  log "ddv-server: main generations:"
  while IFS= read -r line; do
    [[ -n "$line" ]] && log "  $line"
  done < <(bash scripts/multica-daemon-ctl.sh --flavor main --backend systemd status 2>/dev/null || true)
  log "ddv-server: dsh generations:"
  while IFS= read -r line; do
    [[ -n "$line" ]] && log "  $line"
  done < <(bash scripts/dsh-runtime-ctl.sh status 2>/dev/null || true)
}

# --- remote script ---------------------------------------------------------
# One self-contained script streamed over SSH stdin. Target hosts (phone
# servers) have no jq and no go, so every JSON field is read with sed/awk.
write_remote_script() { # $1 mode, $2 svdir, $3 priv, $4 legacy_svc, $5 runtime_root, $6 stage_dir, $7 legacy_svdir, $8 legacy_priv, $9 runit_user, $10 env_file, $11 daemon_args, $12 daemon_home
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
    printf 'SVDIR=%q\n' "$2"
    printf 'PRIV=%q\n' "$3"
    printf 'LEGACY_SVC=%q\n' "$4"
    printf 'RUNTIME_ROOT=%q\n' "$5"
    printf 'STAGE_DIR=%q\n' "$6"
    printf 'LEGACY_SVDIR=%q\n' "${7:-}"
    printf 'LEGACY_PRIV=%q\n' "${8:-}"
    printf 'RUNIT_USER=%q\n' "${9:-}"
    printf 'ENV_FILE=%q\n' "${10:-}"
    printf 'DAEMON_ARGS=%q\n' "${11:-}"
    printf 'DAEMON_HOME=%q\n' "${12:-}"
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
drain_json() {
  local c body first=""
  if [ -n "${DRAIN_JSON:-}" ]; then printf '%s' "$DRAIN_JSON"; return 0; fi
  for c in "$HOME/.multica/daemon-drain.json" "$HOME/.multica/profiles/z/daemon-drain.json" /mnt/workspace/mmx/home/.multica/profiles/z/daemon-drain.json /mnt/workspace/mmx/home/.multica/daemon-drain.json; do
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
  svdir_supervised=no
  if [ -n "${SVDIR:-}" ] && command -v pgrep >/dev/null 2>&1 && pgrep -af 'runsvdir' 2>/dev/null | grep -Fq -- "$SVDIR"; then
    svdir_supervised=yes
  fi
  env_readable=unset
  if [ -n "${ENV_FILE:-}" ]; then
    if [ -r "$ENV_FILE" ]; then env_readable=yes; else env_readable=no; fi
  fi
  legacy_sv_ok=n/a
  lsv="${LEGACY_SVDIR:-${SVDIR:-}}"
  if [ -n "$lsv" ] && [ -e "$lsv/$LEGACY_SVC" ]; then
    legacy_sv_ok=no
    lpriv=()
    [ -n "${LEGACY_PRIV:-}" ] && read -r -a lpriv <<<"$LEGACY_PRIV"
    if [ "${#lpriv[@]}" -gt 0 ]; then
      "${lpriv[@]}" sv status "$lsv/$LEGACY_SVC" >/dev/null 2>&1 \
        && "${lpriv[@]}" test -w "$lsv/$LEGACY_SVC/supervise/control" && legacy_sv_ok=yes
    else
      sv status "$lsv/$LEGACY_SVC" >/dev/null 2>&1 && test -w "$lsv/$LEGACY_SVC/supervise/control" && legacy_sv_ok=yes
    fi
  fi
  printf 'version=%s port=%s active=%s cli=%s writable=%s svdir=%s svdir_supervised=%s legacy_svdir=%s legacy_sv_controllable=%s user=%s home=%s env_file=%s env_readable=%s daemon_args=%s stage_dir=%s\n' \
    "${ver:-missing}" "${port:--}" "$active" "$cli" "$writable" \
    "${SVDIR:--}" "$svdir_supervised" "${LEGACY_SVDIR:--}" "$legacy_sv_ok" \
    "${RUNIT_USER:-$(id -un)}" "${DAEMON_HOME:-${HOME:-}}" "${ENV_FILE:--}" "$env_readable" "${DAEMON_ARGS:--}" "${STAGE_DIR:--}"
  exit 0
fi
if [ "$MODE" = rollout-runit-gen ]; then
  ctl="$STAGE_DIR/multica-daemon-ctl.sh"
  bin="$STAGE_DIR/multica"
  [ -f "$ctl" ] || die "staged controller $ctl missing"
  [ -x "$bin" ] || chmod 0755 "$bin"
  ctl_args=(--flavor main --backend runit --svdir "$SVDIR" --runit-legacy-service "$LEGACY_SVC")
  [ -n "${LEGACY_SVDIR:-}" ] && ctl_args+=(--runit-legacy-svdir "$LEGACY_SVDIR")
  [ -n "${PRIV:-}" ] && ctl_args+=(--runit-priv "$PRIV")
  [ -n "${LEGACY_PRIV:-}" ] && ctl_args+=(--runit-legacy-priv "$LEGACY_PRIV")
  [ -n "${RUNIT_USER:-}" ] && ctl_args+=(--runit-user "$RUNIT_USER")
  [ -n "${ENV_FILE:-}" ] && ctl_args+=(--env-file "$ENV_FILE")
  [ -n "${DAEMON_HOME:-}" ] && ctl_args+=(--runit-home "$DAEMON_HOME")
  [ -n "${DAEMON_ARGS:-}" ] && ctl_args+=(--daemon-args "$DAEMON_ARGS")
  [ -n "${RUNTIME_ROOT:-}" ] && ctl_args+=(--root "$RUNTIME_ROOT")
  [ -n "${DRAIN_JSON:-}" ] && export LEGACY_DRAIN_JSON="$DRAIN_JSON"
  next="$(bash "$ctl" "${ctl_args[@]}" next-gen)"
  rollout_args=(rollout "$next" --binary "$bin" --sha "$SHA" --wait-seconds "$WAIT_SECONDS" --drain-seconds "$DRAIN_SECONDS")
  [ "$FORCE" = 1 ] && rollout_args+=(--force)
  log "runit generational rollout gen=$next sha=$SHA svdir=$SVDIR legacy_svdir=${LEGACY_SVDIR:-$SVDIR}"
  env -u TMPDIR -u GOCACHE -u GOMODCACHE -u npm_config_cache -u BUN_INSTALL_CACHE_DIR \
    bash "$ctl" "${ctl_args[@]}" "${rollout_args[@]}"
  log "rollout complete: gen=$next sha=$SHA tag=$TAG"
else
  die "unknown mode: $MODE"
fi
REMOTE
  } > "$f"
  printf '%s' "$f"
}

probe_remote() { # $1 host, rest = optional config fields
  local host="$1"; shift
  local script
  script="$(write_remote_script probe "$@")"
  ssh -o BatchMode=yes "$host" 'bash -s' < "$script"
}

rollout_remote() { # $1 host, $2 mode, rest = config fields
  local host="$1" mode="$2"; shift 2
  local script
  script="$(write_remote_script "$mode" "$@")"
  ssh -o BatchMode=yes "$host" 'bash -s' < "$script"
}

load_flip5_drain() {
  REMOTE_DRAIN_JSON="$(ssh -n -o BatchMode=yes "$FLIP5_DRAIN_SSH" "cat $FLIP5_DRAIN_PATH")" \
    || die "flip5-server-03: cannot read the drain file as $FLIP5_DRAIN_SSH"
}

# --- local ddv-server helpers ---------------------------------------------

ctl_next_gen() { # $1 = ctl command...
  local out
  out="$("$@" next-gen 2>/dev/null || true)"
  if [[ "$out" =~ ^[0-9]+$ ]]; then
    printf '%s' "$out"
    return 0
  fi
  local max=0 n
  out="$("$@" status 2>/dev/null || true)"
  while IFS= read -r line; do
    n="$(printf '%s' "$line" | awk '$1 == "gen" {print $2}')"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    if (( n > max )); then max=$n; fi
  done <<<"$out"
  printf '%s' $(( max + 1 ))
}

rollout_ddv() {
  local dsh_next main_next from_main=() force_args=()
  [[ "$FORCE" = 1 ]] && force_args=(--force)
  dsh_next="$(ctl_next_gen bash scripts/dsh-runtime-ctl.sh)"
  if [[ "$dsh_next" -eq 1 ]]; then from_main=(--from-main); fi
  log "ddv-server: dsh rollout gen $dsh_next (sha=$SHA)"
  # Do not leak the deploy shell's cache/TMPDIR exports into the generation:
  # multica-daemon-ctl prefers caller values over the predecessor's env file.
  env -u TMPDIR -u GOCACHE -u GOMODCACHE -u npm_config_cache -u BUN_INSTALL_CACHE_DIR \
    bash scripts/dsh-runtime-ctl.sh rollout "$dsh_next" --binary "$AMD64_BIN" --sha "$SHA" \
    --wait-seconds "$WAIT_SECONDS" --drain-seconds "$DRAIN_SECONDS" ${from_main[@]+"${from_main[@]}"} ${force_args[@]+"${force_args[@]}"}

  main_next="$(ctl_next_gen bash scripts/multica-daemon-ctl.sh --flavor main --backend systemd)"
  log "ddv-server: main generational rollout gen $main_next (sha=$SHA, exclude=dsh)"
  env -u TMPDIR -u GOCACHE -u GOMODCACHE -u npm_config_cache -u BUN_INSTALL_CACHE_DIR \
    bash scripts/multica-daemon-ctl.sh --flavor main --backend systemd --exclude-providers dsh \
    rollout "$main_next" --binary "$AMD64_BIN" --sha "$SHA" \
    --wait-seconds "$WAIT_SECONDS" --drain-seconds "$DRAIN_SECONDS" ${force_args[@]+"${force_args[@]}"}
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
    out="$(probe_remote "$MI12S_HOST" "$MI12S_RUNIT_SVDIR" "$MI12S_RUNIT_PRIV" "$MI12S_LEGACY_SERVICE" "$MI12S_RUNTIME_ROOT" "$MI12S_STAGE_DIR" "$MI12S_LEGACY_SVDIR" "$MI12S_LEGACY_PRIV" "$MI12S_RUNIT_USER" "$MI12S_ENV_FILE" "$MI12S_DAEMON_ARGS" "$MI12S_RUNIT_HOME")" || die "mi12s-server-02: probe failed (ssh $MI12S_HOST)"
    log "mi12s-server-02: $out"
  fi
  if [[ -n "${WANT[flip5-server-03]:-}" ]]; then
    load_flip5_drain
    out="$(probe_remote "$FLIP5_DEPLOY_SSH" "$FLIP5_RUNIT_SVDIR" "$FLIP5_PRIV" "$FLIP5_LEGACY_SERVICE" "$FLIP5_RUNTIME_ROOT" "$FLIP5_STAGE_DIR" "$FLIP5_LEGACY_SVDIR" "$FLIP5_LEGACY_PRIV" "$FLIP5_RUNIT_USER" "$FLIP5_ENV_FILE" "$FLIP5_DAEMON_ARGS" "$FLIP5_RUNIT_HOME")" || die "flip5-server-03: probe failed (ssh $FLIP5_DEPLOY_SSH)"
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
  log "mi12s-server-02: staging arm64 binary + controller at $MI12S_STAGE_DIR"
  ssh -o BatchMode=yes "$MI12S_HOST" "mkdir -p '$MI12S_STAGE_DIR'"
  scp -q "$ARM64_BIN" "$MI12S_HOST:${MI12S_STAGE_DIR}/multica"
  scp -q scripts/multica-daemon-ctl.sh "$MI12S_HOST:${MI12S_STAGE_DIR}/multica-daemon-ctl.sh"
  rollout_remote "$MI12S_HOST" rollout-runit-gen "$MI12S_RUNIT_SVDIR" "$MI12S_RUNIT_PRIV" "$MI12S_LEGACY_SERVICE" "$MI12S_RUNTIME_ROOT" "$MI12S_STAGE_DIR" "$MI12S_LEGACY_SVDIR" "$MI12S_LEGACY_PRIV" "$MI12S_RUNIT_USER" "$MI12S_ENV_FILE" "$MI12S_DAEMON_ARGS" "$MI12S_RUNIT_HOME" \
    || die "mi12s-server-02 rollout failed"
  log "mi12s-server-02: rollout complete"
fi

if [[ -n "${WANT[flip5-server-03]:-}" ]]; then
  [[ "$FORCE" = 1 ]] || load_flip5_drain
  log "flip5-server-03: staging arm64 binary + controller at $FLIP5_STAGE_DIR (ssh $FLIP5_DEPLOY_SSH)"
  ssh -o BatchMode=yes "$FLIP5_DEPLOY_SSH" "mkdir -p '$FLIP5_STAGE_DIR'"
  scp -q "$ARM64_BIN" "$FLIP5_DEPLOY_SSH:${FLIP5_STAGE_DIR}/multica"
  scp -q scripts/multica-daemon-ctl.sh "$FLIP5_DEPLOY_SSH:${FLIP5_STAGE_DIR}/multica-daemon-ctl.sh"
  rollout_remote "$FLIP5_DEPLOY_SSH" rollout-runit-gen "$FLIP5_RUNIT_SVDIR" "$FLIP5_PRIV" "$FLIP5_LEGACY_SERVICE" "$FLIP5_RUNTIME_ROOT" "$FLIP5_STAGE_DIR" "$FLIP5_LEGACY_SVDIR" "$FLIP5_LEGACY_PRIV" "$FLIP5_RUNIT_USER" "$FLIP5_ENV_FILE" "$FLIP5_DAEMON_ARGS" "$FLIP5_RUNIT_HOME" \
    || die "flip5-server-03 rollout failed"
  log "flip5-server-03: rollout complete"
fi

verify_runtimes
log "done: $TAG rolled out to $HOSTS (sha $SHA)"
