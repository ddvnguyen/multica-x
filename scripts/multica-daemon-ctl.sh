#!/usr/bin/env bash
# multica-daemon-ctl — generational blue-green rollout controller for the
# Multica runtime daemon (M-916 S5b, M-1310).
#
#   multica-daemon-ctl.sh [--flavor main|dsh] [--backend systemd|runit]
#       [--root DIR] [--svdir DIR] [--sv-cmd CMD] [--runit-priv PREFIX]
#       [--providers CSV] [--exclude-providers CSV] [--extra-env FILE]
#       [--unit-dir DIR] [--unit-src FILE] [--legacy-drain-file FILE]
#       [--runit-legacy-service NAME]
#       rollout <gen> --binary <path> [--sha <sha>] [--wait-seconds N]
#       [--drain-seconds N] [--from-main] [--force] [--dry-run]
#   multica-daemon-ctl.sh [--flavor main|dsh] ... status
#   multica-daemon-ctl.sh ... next-gen
#
# Layout under the runtime root (default: ~/.multica/main-runtime for main,
# ~/.multica/dsh-runtime for dsh):
#   daemon.id                 shared per-machine daemon_id (all generations)
#   releases/<sha>/multica    immutable release binary (chmod 0555)
#   gens/<gen>/current        symlink -> ../../releases/<sha>
#   gens/<gen>/env            per-gen environment file (0600)
#   gens/<gen>/daemon-drain.json  per-gen drain credential (port/token/ids)
#   gens/<gen>/retired        sentinel written once /drain/retire is accepted
#   gens/<gen>/sv/{run,finish}    per-gen runit service (runit backend)
#
# Every rollout stages an immutable release, starts the new generation,
# health-gates it on /health status=running, then asks the newest unretired
# predecessor to retire via POST /drain/retire (permanent claim barrier:
# active tasks finish on their own binary, new runs claim on the successor,
# then the old generation exits 0 without deregistering). All live
# predecessor generations below <gen> are handed to the successor through
# MULTICA_DAEMON_PREDECESSOR_PEERS (comma-separated id@addr); the singular
# MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID / _ADDR vars still point at the
# newest active predecessor for older binaries. Older generations already
# retiring keep draining untouched (never re-retired). MAX_CONCURRENT_GENS=3
# refuses a new generation while 3 older ones are still active unless
# --force is passed.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CURL_BIN="${CURL_BIN:-curl}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
UNIT_DIR="${SYSTEMD_USER_DIR:-$HOME/.config/systemd/user}"
SV_CMD="${SV_CMD:-sv}"
PGREP_BIN="${PGREP_BIN:-pgrep}"
RUNIT_SVDIR="${RUNIT_SVDIR:-}"
RUNIT_LEGACY_SVDIR="${RUNIT_LEGACY_SVDIR:-}"
RUNIT_PRIV="${RUNIT_PRIV:-}"
RUNIT_LEGACY_PRIV="${RUNIT_LEGACY_PRIV:-}"
RUNIT_USER="${RUNIT_USER:-}"
RUNIT_ENV_FILE="${RUNIT_ENV_FILE:-}"
RUNIT_HOME="${RUNIT_HOME:-}"
DAEMON_ARGS="${MULTICA_DAEMON_EXTRA_ARGS:-}"
DAEMON_ARGS_SET=0
LEGACY_SERVICE="${RUNIT_LEGACY_SERVICE:-multica}"
LEGACY_DRAIN_FILE="${LEGACY_DRAIN_FILE:-}"
LEGACY_DRAIN_JSON="${LEGACY_DRAIN_JSON:-}"
FLAVOR="main"
BACKEND=""
ROOT=""
UNIT_PREFIX=""
UNIT_SRC=""
PROVIDERS=""
PROVIDERS_SET=0
EXCLUDE_PROVIDERS=""
EXCLUDE_SET=0
MESSAGE_SINK_VAL=""
EXTRA_ENV_FILE="${RUNTIME_EXTRA_ENV:-}"
DRY_RUN=0
FORCE=0
MAX_CONCURRENT_GENS="${MAX_CONCURRENT_GENS:-3}"
PREFIX="multica-daemon-ctl"

die() { printf '%s: %s\n' "$PREFIX" "$*" >&2; exit 1; }
log() { printf '%s\n' "$*"; }

# --- option parsing --------------------------------------------------------

while [[ $# -gt 0 ]]; do
  case "$1" in
    --flavor) FLAVOR="${2:?--flavor needs a value}"; shift 2 ;;
    --backend) BACKEND="${2:?--backend needs a value}"; shift 2 ;;
    --root) ROOT="${2:?--root needs a value}"; shift 2 ;;
    --svdir) RUNIT_SVDIR="${2:?--svdir needs a value}"; shift 2 ;;
    --runit-legacy-svdir) RUNIT_LEGACY_SVDIR="${2:?--runit-legacy-svdir needs a value}"; shift 2 ;;
    --sv-cmd) SV_CMD="${2:?--sv-cmd needs a value}"; shift 2 ;;
    --runit-priv) RUNIT_PRIV="${2-}"; shift 2 ;;
    --runit-legacy-priv) RUNIT_LEGACY_PRIV="${2-}"; shift 2 ;;
    --runit-user) RUNIT_USER="${2-}"; shift 2 ;;
    --runit-home) RUNIT_HOME="${2-}"; shift 2 ;;
    --env-file) RUNIT_ENV_FILE="${2-}"; shift 2 ;;
    --daemon-args) DAEMON_ARGS="${2-}"; DAEMON_ARGS_SET=1; shift 2 ;;
    --unit-dir) UNIT_DIR="${2:?--unit-dir needs a value}"; shift 2 ;;
    --unit-src) UNIT_SRC="${2:?--unit-src needs a value}"; shift 2 ;;
    --providers) PROVIDERS="${2-}"; PROVIDERS_SET=1; shift 2 ;;
    --exclude-providers) EXCLUDE_PROVIDERS="${2-}"; EXCLUDE_SET=1; shift 2 ;;
    --extra-env) EXTRA_ENV_FILE="${2:?--extra-env needs a value}"; shift 2 ;;
    --legacy-drain-file) LEGACY_DRAIN_FILE="${2:?--legacy-drain-file needs a value}"; shift 2 ;;
    --runit-legacy-service) LEGACY_SERVICE="${2:?--runit-legacy-service needs a value}"; shift 2 ;;
    -*) die "unknown global option: $1" ;;
    *) break ;;
  esac
done

case "$FLAVOR" in
  dsh)
    PREFIX="dsh-runtime-ctl"
    ROOT="${ROOT:-${DSH_RUNTIME_ROOT:-$HOME/.multica/dsh-runtime}}"
    PROFILE_PREFIX="dsh-gen"
    UNIT_PREFIX="multica-daemon-dsh@"
    UNIT_SRC="${UNIT_SRC:-${DSH_RUNTIME_UNIT_SRC:-$SCRIPT_DIR/../deploy/systemd/multica-daemon-dsh@.service}}"
    if [[ "$PROVIDERS_SET" == 0 ]]; then PROVIDERS="dsh"; fi
    MESSAGE_SINK_VAL="dsh"
    if [[ -z "$EXTRA_ENV_FILE" && -n "${DSH_RUNTIME_EXTRA_ENV:-}" ]]; then
      EXTRA_ENV_FILE="$DSH_RUNTIME_EXTRA_ENV"
    fi
    ;;
  main)
    PREFIX="multica-daemon-ctl"
    ROOT="${ROOT:-${MAIN_RUNTIME_ROOT:-$HOME/.multica/main-runtime}}"
    PROFILE_PREFIX="main-gen"
    UNIT_PREFIX="multica-daemon-gen@"
    UNIT_SRC="${UNIT_SRC:-${MAIN_RUNTIME_UNIT_SRC:-$SCRIPT_DIR/../deploy/systemd/multica-daemon-gen@.service}}"
    ;;
  *) die "unknown flavor: $FLAVOR (expected main or dsh)" ;;
esac

if [[ -z "$BACKEND" ]]; then
  if command -v "$SYSTEMCTL_BIN" >/dev/null 2>&1; then
    BACKEND="systemd"
  else
    BACKEND="runit"
  fi
fi
case "$BACKEND" in
  systemd|runit) ;;
  *) die "unknown backend: $BACKEND (expected systemd or runit)" ;;
esac

# --- generic helpers -------------------------------------------------------

run() {
  if [[ "$DRY_RUN" == 1 ]]; then log "dry-run: $*"; else "$@"; fi
}

json_field() { # $1 = file, $2 = key (string or number)
  local file="$1" key="$2"
  [[ -f "$file" ]] || return 1
  local out
  out="$(sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" "$file" | head -n 1)"
  if [[ -z "$out" ]]; then
    out="$(sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" "$file" | head -n 1)"
  fi
  [[ -n "$out" ]] || return 1
  printf '%s' "$out"
}

json_text_field() { # $1 = flat JSON text, $2 = key
  local text="$1" key="$2" out
  out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\"\([^\"]*\)\".*/\1/p" | head -n 1)"
  if [[ -z "$out" ]]; then
    out="$(printf '%s' "$text" | sed -n "s/.*\"$key\"[[:space:]]*:[[:space:]]*\([0-9][0-9]*\).*/\1/p" | head -n 1)"
  fi
  [[ -n "$out" ]] && printf '%s' "$out"
}

# HOME of the daemon user. On runit the controller may run over SSH with a
# different HOME, so per-machine state follows --runit-home when given.
daemon_home() {
  if [[ "$BACKEND" == runit && -n "$RUNIT_HOME" ]]; then
    printf '%s' "$RUNIT_HOME"
  else
    printf '%s' "$HOME"
  fi
}

shared_daemon_id() {
  local id_file="$ROOT/daemon.id"
  if [[ -s "$id_file" ]]; then cat "$id_file"; return; fi
  # Seed from the default profile's machine id so the generational daemon
  # registers the same daemon_id the main daemon already has.
  local home_id; home_id="$(daemon_home)/.multica/daemon.id"
  if [[ -s "$home_id" ]]; then
    mkdir -p "$ROOT"; cp "$home_id" "$id_file"; chmod 600 "$id_file"
    cat "$id_file"; return
  fi
  local id=""
  [[ -r /proc/sys/kernel/random/uuid ]] && id="$(cat /proc/sys/kernel/random/uuid)"
  [[ -z "$id" ]] && id="$(uuidgen 2>/dev/null || true)"
  [[ -n "$id" ]] || die "cannot mint a daemon_id (no /proc uuid, no uuidgen)"
  mkdir -p "$ROOT"; printf '%s\n' "$id" > "$id_file"; chmod 600 "$id_file"
  printf '%s' "$id"
}

latest_gen_below() {
  local below="$1" d n best=""
  [[ -d "$ROOT/gens" ]] || return 1
  for d in "$ROOT"/gens/*/; do
    n="$(basename "$d")"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    (( n < below )) || continue
    if [[ -z "$best" ]] || (( n > best )); then best="$n"; fi
  done
  [[ -n "$best" ]] && printf '%s' "$best"
}

max_gen() {
  local d n max=0
  [[ -d "$ROOT/gens" ]] || { printf '0'; return 0; }
  for d in "$ROOT"/gens/*/; do
    n="$(basename "$d")"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    (( n > max )) && max="$n"
  done
  printf '%s' "$max"
}

# --- backend abstraction ---------------------------------------------------

unit_name() {
  if [[ "$BACKEND" == systemd ]]; then
    printf '%s%s.service' "$UNIT_PREFIX" "$1"
  elif [[ "$FLAVOR" == dsh ]]; then
    printf 'multica-dsh-gen-%s' "$1"
  else
    printf 'multica-gen-%s' "$1"
  fi
}

runit_priv() {
  if [[ -n "$RUNIT_PRIV" ]]; then
    # shellcheck disable=SC2086
    $RUNIT_PRIV "$@"
  else
    "$@"
  fi
}

runit_sv() {
  if [[ -n "$RUNIT_PRIV" ]]; then
    # shellcheck disable=SC2086
    $RUNIT_PRIV "$SV_CMD" "$@"
  else
    "$SV_CMD" "$@"
  fi
}

runit_legacy_priv() {
  local priv="${RUNIT_LEGACY_PRIV:-$RUNIT_PRIV}"
  if [[ -n "$priv" ]]; then
    # shellcheck disable=SC2086
    $priv "$@"
  else
    "$@"
  fi
}

runit_legacy_sv() {
  local priv="${RUNIT_LEGACY_PRIV:-$RUNIT_PRIV}"
  if [[ -n "$priv" ]]; then
    # shellcheck disable=SC2086
    $priv "$SV_CMD" "$@"
  else
    "$SV_CMD" "$@"
  fi
}

runit_legacy_svdir() {
  printf '%s' "${RUNIT_LEGACY_SVDIR:-$RUNIT_SVDIR}"
}

# A runit generation is active while its symlink exists in the active
# runsvdir and it has not been marked down.
runit_service_active() {
  local svc="$1"
  [[ -n "$RUNIT_SVDIR" && -e "$RUNIT_SVDIR/$svc" ]] || return 1
  [[ -e "$RUNIT_SVDIR/$svc/down" ]] && return 1
  return 0
}

systemd_gen_is_active() {
  local state
  state="$("$SYSTEMCTL_BIN" --user is-active "$1" 2>/dev/null || true)"
  [[ "$state" == "active" ]]
}

gen_is_active() {
  local gen="$1"
  if [[ "$BACKEND" == systemd ]]; then
    systemd_gen_is_active "$(unit_name "$gen")"
  else
    runit_service_active "$(unit_name "$gen")"
  fi
}

active_gens_below() { # $1 = target gen; print active gens below, ascending
  local below="$1" d n
  [[ -d "$ROOT/gens" ]] || return 0
  local out=""
  for d in "$ROOT"/gens/*/; do
    n="$(basename "$d")"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    (( n < below )) || continue
    gen_is_active "$n" && out="$out$n"$'\n'
  done
  [[ -n "$out" ]] && printf '%s' "$out" | sort -n
}

legacy_main_active() {
  if [[ "$FLAVOR" != main ]]; then return 1; fi
  if [[ "$BACKEND" == systemd ]]; then
    systemd_gen_is_active "multica-daemon.service"
  else
    local lsvdir; lsvdir="$(runit_legacy_svdir)"
    [[ -n "$lsvdir" && -e "$lsvdir/$LEGACY_SERVICE" && ! -e "$lsvdir/$LEGACY_SERVICE/down" ]]
  fi
}

# --- health / drain helpers ------------------------------------------------

wait_for_health() {
  local port="$1" seconds="$2" body=""
  local deadline=$(( SECONDS + seconds ))
  while (( SECONDS < deadline )); do
    body="$("$CURL_BIN" -sS --max-time 2 "http://127.0.0.1:$port/health" 2>/dev/null || true)"
    case "$body" in
      *'"status":"running"'*) return 0 ;;
    esac
    sleep 1
  done
  return 1
}

# drain_begin_and_wait opens an expiring drain lease and polls until drained.
# Used for pre-retire predecessors and for the --from-main bootstrap drain of
# the main daemon in the legacy dsh flow.
drain_begin_and_wait() {
  local port="$1" token="$2" unit="$3" drain_seconds="$4"
  local resp lease_token status
  local deadline=$(( SECONDS + drain_seconds ))
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"$PREFIX\",\"unit\":\"$unit\",\"timeout_seconds\":$drain_seconds}" \
    "http://127.0.0.1:$port/drain/begin" 2>/dev/null || true)"
  lease_token="$(printf '%s' "$resp" | sed -n 's/.*"token"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)"
  [[ -n "$lease_token" ]] || die "$unit: /drain/begin gave no lease token (body: $resp)"
  while (( SECONDS < deadline )); do
    status="$("$CURL_BIN" -sS --max-time 10 -X POST \
      -H "Authorization: Bearer $token" -H "X-Multica-Drain-Token: $lease_token" \
      "http://127.0.0.1:$port/drain/status" 2>/dev/null || true)"
    case "$status" in
      *'"status":"drained"'*) return 0 ;;
      *'"status":"expired"'*|*'"status":"aborted"'*)
        die "$unit: drain lease ended ($status) before draining" ;;
    esac
    sleep 2
  done
  die "$unit: drain lease never reported drained within ${drain_seconds}s"
}

# --- peer / legacy discovery -----------------------------------------------

legacy_drain_body() { # prints drain JSON for the legacy main daemon
  if [[ -n "$LEGACY_DRAIN_JSON" ]]; then
    printf '%s' "$LEGACY_DRAIN_JSON"
    return 0
  fi
  local c first="" port body
  local candidates=()
  [[ -n "$LEGACY_DRAIN_FILE" ]] && candidates+=("$LEGACY_DRAIN_FILE")
  if [[ "$FLAVOR" == dsh ]]; then
    candidates+=("${MAIN_DRAIN_FILE:-$HOME/.multica/daemon-drain.json}")
  else
    candidates+=(
      "${MAIN_DRAIN_FILE:-$HOME/.multica/daemon-drain.json}"
      "$HOME/.multica/profiles/z/daemon-drain.json"
      "/mnt/workspace/mmx/home/.multica/daemon-drain.json"
      "/mnt/workspace/mmx/home/.multica/profiles/z/daemon-drain.json"
    )
  fi
  for c in "${candidates[@]}"; do
    [[ -n "$c" && -r "$c" ]] || continue
    body="$(cat "$c")"
    port="$(json_text_field "$body" port || true)"
    if [[ -n "$port" ]] && "$CURL_BIN" -sS --max-time 2 "http://127.0.0.1:$port/health" >/dev/null 2>&1; then
      printf '%s' "$body"
      return 0
    fi
    [[ -n "$first" ]] || first="$body"
  done
  [[ -n "$first" ]] && printf '%s' "$first"
  return 0
}

# --- systemd backend -------------------------------------------------------

systemd_disable_gen() { # $1 = gen
  run "$SYSTEMCTL_BIN" --user disable "$(unit_name "$1")" \
    || log "warning: could not disable $(unit_name "$1") (disable it by hand)" >&2
}

wait_systemd_inactive() { # $1 = unit, $2 = seconds
  local unit="$1" seconds="$2" state
  local deadline=$(( SECONDS + seconds ))
  while (( SECONDS < deadline )); do
    state="$("$SYSTEMCTL_BIN" --user is-active "$unit" 2>/dev/null || true)"
    [[ "$state" == "inactive" || "$state" == "failed" ]] && return 0
    sleep 1
  done
  return 1
}

retire_systemd_gen() { # $1 = gen, $2 = drain_seconds
  local gen="$1" drain_seconds="$2"
  local drain_file="$ROOT/gens/$gen/daemon-drain.json"
  local port token unit
  unit="$(unit_name "$gen")"
  port="$(json_field "$drain_file" port || true)"
  token="$(json_field "$drain_file" token || true)"
  if [[ -z "$port" || -z "$token" ]]; then
    log "gen $gen: no drain credential; stopping unit gracefully"
    run "$SYSTEMCTL_BIN" --user stop "$unit" || true
    systemd_disable_gen "$gen"
    return 0
  fi
  local body="{\"actor\":\"$PREFIX\",\"unit\":\"$unit\"}"
  local resp code
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "$body" -w $'\n%{http_code}' "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
  code="$(printf '%s' "$resp" | tail -n 1)"
  if [[ "$code" == "200" ]]; then
    log "gen $gen: retire accepted; disabling unit, then waiting for it to drain and exit 0"
    [[ "$DRY_RUN" == 1 ]] || : > "$ROOT/gens/$gen/retired"
    systemd_disable_gen "$gen"
    wait_systemd_inactive "$unit" "$drain_seconds" && return 0
    die "gen $gen did not exit within ${drain_seconds}s after retire (refusing to kill it; check its log)"
  fi
  if [[ "$code" != "404" ]]; then
    die "gen $gen: /drain/retire returned HTTP ${code:-no-response} (body: $resp)"
  fi
  log "gen $gen: no /drain/retire on this binary; falling back to /drain/begin"
  drain_begin_and_wait "$port" "$token" "$unit" "$drain_seconds"
  [[ "$DRY_RUN" == 1 ]] || : > "$ROOT/gens/$gen/retired"
  systemd_disable_gen "$gen"
  run "$SYSTEMCTL_BIN" --user stop "$unit" || true
  wait_systemd_inactive "$unit" "$drain_seconds" && return 0
  die "gen $gen still active after graceful stop (refusing to kill it)"
}

retire_systemd_legacy_main() { # $1 = drain body/json, $2 = drain_seconds
  local drain_body="$1" drain_seconds="$2"
  local unit="multica-daemon.service"
  local port token
  port="$(json_text_field "$drain_body" port || true)"
  token="$(json_text_field "$drain_body" token || true)"
  if [[ "$FORCE" == 1 ]]; then
    log "legacy main daemon: force stopping $unit without drain"
    run "$SYSTEMCTL_BIN" --user stop "$unit" || true
    run "$SYSTEMCTL_BIN" --user disable "$unit" || true
    return 0
  fi
  if [[ -z "$port" || -z "$token" ]]; then
    die "legacy main daemon has no readable drain credential; refusing to retire $unit without drain (pass --force for break-glass)"
  fi
  local resp code
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"$PREFIX\",\"unit\":\"$unit\"}" -w $'\n%{http_code}' \
    "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
  code="$(printf '%s' "$resp" | tail -n 1)"
  if [[ "$code" == "200" ]]; then
    log "legacy main daemon: retire accepted; disabling $unit and waiting for it to exit 0"
    run "$SYSTEMCTL_BIN" --user disable "$unit" || true
    wait_systemd_inactive "$unit" "$drain_seconds" && return 0
    die "legacy main daemon $unit did not exit within ${drain_seconds}s after retire (refusing to kill it)"
  fi
  if [[ "$code" == "404" ]]; then
    log "legacy main daemon: no /drain/retire on this binary; falling back to /drain/begin"
    drain_begin_and_wait "$port" "$token" "$unit" "$drain_seconds"
    run "$SYSTEMCTL_BIN" --user disable "$unit" || true
    run "$SYSTEMCTL_BIN" --user stop "$unit" || true
    wait_systemd_inactive "$unit" "$drain_seconds" && return 0
    die "legacy main daemon $unit still active after graceful stop (refusing to kill it)"
  fi
  die "legacy main daemon: /drain/retire returned HTTP ${code:-no-response} (body: $resp)"
}

# --- runit backend ---------------------------------------------------------

runit_svdir_is_supervised() { # checks whether a live runsvdir watches $RUNIT_SVDIR
  [[ -n "$RUNIT_SVDIR" ]] || return 1
  if command -v "$PGREP_BIN" >/dev/null 2>&1; then
    "$PGREP_BIN" -af 'runsvdir' 2>/dev/null | grep -Fq -- "$RUNIT_SVDIR"
    return $?
  fi
  return 1
}

runit_legacy_sv_is_controllable() {
  local lsvdir; lsvdir="$(runit_legacy_svdir)"
  [[ -n "$lsvdir" && -e "$lsvdir/$LEGACY_SERVICE" ]] || return 1
  runit_legacy_sv status "$lsvdir/$LEGACY_SERVICE" >/dev/null 2>&1 || return 1
  # `sv status` only reads; `sv once` writes the control pipe.
  runit_legacy_priv test -w "$lsvdir/$LEGACY_SERVICE/supervise/control"
}

# Preflight runit requirements BEFORE starting a successor generation so a
# failure never leaves both legacy and successor daemons running.
preflight_runit() { # $1 = legacy_active (0/1)
  local legacy_active="${1:-0}"
  if ! runit_svdir_is_supervised; then
    die "runit preflight failed: no live runsvdir is watching $RUNIT_SVDIR (install/start multica-gens first; see deploy/runit/multica-gens-run.template)"
  fi
  if [[ -n "$RUNIT_ENV_FILE" && ! -r "$RUNIT_ENV_FILE" ]]; then
    die "runit preflight failed: env file $RUNIT_ENV_FILE is not readable by $(id -un) (gens should inherit env from the root-installed multica-gens supervisor)"
  fi
  if [[ "$legacy_active" == 1 ]] && ! runit_legacy_sv_is_controllable; then
    local lsvdir; lsvdir="$(runit_legacy_svdir)"
    die "runit preflight failed: cannot control legacy service $lsvdir/$LEGACY_SERVICE via '$SV_CMD' (needs status and write access to supervise/control; check supervise/ permissions or --runit-legacy-priv)"
  fi
}

write_runit_service() { # $1 = gen
  local gen="$1"
  local gen_dir="$ROOT/gens/$gen"
  local sv_dir="$gen_dir/sv"
  local svc; svc="$(unit_name "$gen")"
  local profile="${PROFILE_PREFIX}${gen}"
  run mkdir -p "$sv_dir"
  if [[ "$DRY_RUN" == 1 ]]; then
    log "dry-run: would write $sv_dir/run, $sv_dir/finish and symlink $RUNIT_SVDIR/$svc"
    return 0
  fi
  cat > "$sv_dir/run" <<EOF
#!/bin/sh
exec 2>&1
GEN_DIR='$gen_dir'
cd "\${HOME:-.}" || exit 1
if [ -n '$RUNIT_ENV_FILE' ] && [ -r '$RUNIT_ENV_FILE' ]; then
  set -a
  . '$RUNIT_ENV_FILE'
  set +a
fi
while IFS= read -r line; do
  case "\$line" in ''|'#'*) continue ;; esac
  export "\$line"
done < "\$GEN_DIR/env"
EXTRA_ARGS="\${MULTICA_DAEMON_EXTRA_ARGS:-}"
if [ -n '$RUNIT_USER' ] && [ "\$(id -u)" = "0" ]; then
  # shellcheck disable=SC2086
  exec chpst -u '$RUNIT_USER' "\$GEN_DIR/current/multica" --profile '$profile' daemon start --foreground --no-auto-reload --no-auto-update \$EXTRA_ARGS
fi
# shellcheck disable=SC2086
exec "\$GEN_DIR/current/multica" --profile '$profile' daemon start --foreground --no-auto-reload --no-auto-update \$EXTRA_ARGS
EOF
  # runsv runs finish after the child exits, before deciding to respawn.
  # A clean retire (exit 0 + retired sentinel) marks down, asks runsv to
  # exit, and unlinks the generation from the active runsvdir so a retired
  # generation can never come back next to its successor.
  cat > "$sv_dir/finish" <<EOF
#!/bin/sh
rc="\${1:-1}"
GEN_DIR='$gen_dir'
SVDIR='$RUNIT_SVDIR'
SVC='$svc'
SV_CMD='$SV_CMD'
PRIV='$RUNIT_PRIV'
if [ "\$rc" = "0" ] && [ -f "\$GEN_DIR/retired" ]; then
  : > "\$GEN_DIR/down"
  : > "\$GEN_DIR/finished"
  # Stop and exit runsv while cwd (.) is still valid, BEFORE unlinking.
  if [ -n "\$PRIV" ]; then
    \$PRIV "\$SV_CMD" once . >/dev/null 2>&1 || true
    \$PRIV "\$SV_CMD" down . >/dev/null 2>&1 || true
    \$PRIV "\$SV_CMD" exit . >/dev/null 2>&1 || true
    \$PRIV rm -f "\$SVDIR/\$SVC" 2>/dev/null || true
  else
    "\$SV_CMD" once . >/dev/null 2>&1 || true
    "\$SV_CMD" down . >/dev/null 2>&1 || true
    "\$SV_CMD" exit . >/dev/null 2>&1 || true
    rm -f "\$SVDIR/\$SVC" 2>/dev/null || true
  fi
  exit 0
fi
exit 0
EOF
  chmod 0755 "$sv_dir/run" "$sv_dir/finish"
  runit_priv mkdir -p "$RUNIT_SVDIR"
  runit_priv ln -sfn "$sv_dir" "$RUNIT_SVDIR/$svc"
  # runsvdir watches the symlink; an explicit start is harmless when the
  # supervisor has not picked the service up yet.
  runit_sv start "$RUNIT_SVDIR/$svc" >/dev/null 2>&1 || true
}

wait_runit_gen_gone() { # $1 = svc, $2 = gen, $3 = seconds
  local svc="$1" gen="$2" seconds="$3"
  local deadline=$(( SECONDS + seconds ))
  while (( SECONDS < deadline )); do
    [[ -f "$ROOT/gens/$gen/finished" ]] && return 0
    [[ ! -e "$RUNIT_SVDIR/$svc" ]] && return 0
    sleep 1
  done
  return 1
}

wait_runit_legacy_stopped() { # $1 = port, $2 = seconds
  local port="$1" seconds="$2" st lsvdir
  lsvdir="$(runit_legacy_svdir)"
  local deadline=$(( SECONDS + seconds ))
  while (( SECONDS < deadline )); do
    if command -v "$SV_CMD" >/dev/null 2>&1; then
      # Require supervisor confirmation when sv is available: a single failed
      # health probe must never count as stopped while runsv can respawn it.
      st="$(runit_legacy_sv status "$lsvdir/$LEGACY_SERVICE" 2>&1 || true)"
      case "$st" in
        *"down:"*|*"not running"*) return 0 ;;
      esac
    elif [[ -n "$port" ]] && ! "$CURL_BIN" -sS --max-time 2 "http://127.0.0.1:$port/health" >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

retire_runit_gen() { # $1 = gen, $2 = drain_seconds
  local gen="$1" drain_seconds="$2"
  local drain_file="$ROOT/gens/$gen/daemon-drain.json"
  local svc port token
  svc="$(unit_name "$gen")"
  port="$(json_field "$drain_file" port || true)"
  token="$(json_field "$drain_file" token || true)"
  if [[ -z "$port" || -z "$token" ]]; then
    log "gen $gen: no drain credential; marking service down and unlinking"
    runit_priv touch "$RUNIT_SVDIR/$svc/down" 2>/dev/null || touch "$RUNIT_SVDIR/$svc/down" 2>/dev/null || true
    runit_priv rm -f "$RUNIT_SVDIR/$svc" 2>/dev/null || rm -f "$RUNIT_SVDIR/$svc" 2>/dev/null || true
    return 0
  fi
  # Write the retired sentinel and fail-closed `sv once` BEFORE sending
  # /drain/retire so runsv cannot respawn and finish always sees the sentinel.
  [[ "$DRY_RUN" == 1 ]] || : > "$ROOT/gens/$gen/retired"
  if ! runit_sv once "$RUNIT_SVDIR/$svc" >/dev/null 2>&1; then
    [[ "$DRY_RUN" == 1 ]] || rm -f "$ROOT/gens/$gen/retired"
    die "gen $gen: cannot control runit service $RUNIT_SVDIR/$svc via '$SV_CMD once' (check supervise/ permissions); aborting BEFORE /drain/retire"
  fi
  local resp code
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"$PREFIX\",\"unit\":\"$svc\"}" -w $'\n%{http_code}' \
    "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
  code="$(printf '%s' "$resp" | tail -n 1)"
  if [[ "$code" == "200" ]]; then
    log "gen $gen: retire accepted; waiting for it to drain, exit 0 and self-clean"
    wait_runit_gen_gone "$svc" "$gen" "$drain_seconds" && return 0
    die "gen $gen did not exit within ${drain_seconds}s after retire (refusing to kill it; check its log)"
  fi
  if [[ "$code" != "404" ]]; then
    [[ "$DRY_RUN" == 1 ]] || rm -f "$ROOT/gens/$gen/retired"
    runit_sv up "$RUNIT_SVDIR/$svc" >/dev/null 2>&1 || true
    die "gen $gen: /drain/retire returned HTTP ${code:-no-response} (body: $resp)"
  fi
  log "gen $gen: no /drain/retire on this binary; falling back to /drain/begin"
  drain_begin_and_wait "$port" "$token" "$svc" "$drain_seconds"
  runit_priv touch "$RUNIT_SVDIR/$svc/down" 2>/dev/null || touch "$RUNIT_SVDIR/$svc/down" 2>/dev/null || true
  runit_sv down "$RUNIT_SVDIR/$svc" >/dev/null 2>&1 || true
  runit_sv exit "$RUNIT_SVDIR/$svc" >/dev/null 2>&1 || true
  runit_priv rm -f "$RUNIT_SVDIR/$svc" 2>/dev/null || rm -f "$RUNIT_SVDIR/$svc" 2>/dev/null || true
  log "gen $gen: drained and stopped gracefully"
  return 0
}

retire_runit_legacy_main() { # $1 = drain body, $2 = drain_seconds
  local drain_body="$1" drain_seconds="$2"
  local port token svc_dir lsvdir
  port="$(json_text_field "$drain_body" port || true)"
  token="$(json_text_field "$drain_body" token || true)"
  lsvdir="$(runit_legacy_svdir)"
  svc_dir="$lsvdir/$LEGACY_SERVICE"
  if [[ "$FORCE" == 1 ]]; then
    log "legacy main daemon: force stopping $LEGACY_SERVICE without drain"
    [[ -e "$svc_dir" ]] && { runit_legacy_priv touch "$svc_dir/down" 2>/dev/null || true; }
    runit_legacy_sv down "$svc_dir" >/dev/null 2>&1 || die "legacy main daemon: cannot control $svc_dir via '$SV_CMD down'"
    return 0
  fi
  if [[ -z "$port" || -z "$token" ]]; then
    die "legacy main daemon has no readable drain credential; refusing to retire $LEGACY_SERVICE without drain (pass --force for break-glass)"
  fi
  # Fail closed BEFORE sending /drain/retire: if sv cannot control supervise/
  # (e.g. root 0700), runsv would respawn the legacy daemon after exit 0.
  if ! runit_legacy_sv once "$svc_dir" >/dev/null 2>&1; then
    die "legacy main daemon: cannot control $svc_dir via '$SV_CMD once' (check supervise/ permissions or pass --runit-legacy-priv); aborting BEFORE /drain/retire"
  fi
  local resp code
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"$PREFIX\",\"unit\":\"$LEGACY_SERVICE\"}" -w $'\n%{http_code}' \
    "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
  code="$(printf '%s' "$resp" | tail -n 1)"
  if [[ "$code" == "200" ]]; then
    log "legacy main daemon: retire accepted; $LEGACY_SERVICE set to once so runsv does not respawn it"
    [[ -e "$svc_dir" ]] && { runit_legacy_priv touch "$svc_dir/down" 2>/dev/null || log "warning: could not touch $svc_dir/down" >&2; }
    wait_runit_legacy_stopped "$port" "$drain_seconds" && return 0
    die "legacy main daemon $LEGACY_SERVICE did not exit within ${drain_seconds}s after retire (refusing to kill it)"
  fi
  if [[ "$code" == "404" ]]; then
    log "legacy main daemon: no /drain/retire on this binary; falling back to /drain/begin"
    drain_begin_and_wait "$port" "$token" "$LEGACY_SERVICE" "$drain_seconds"
    [[ -e "$svc_dir" ]] && { runit_legacy_priv touch "$svc_dir/down" 2>/dev/null || true; }
    runit_legacy_sv down "$svc_dir" >/dev/null 2>&1 || die "legacy main daemon: cannot stop $svc_dir via '$SV_CMD down'"
    wait_runit_legacy_stopped "$port" "$drain_seconds" && return 0
    die "legacy main daemon $LEGACY_SERVICE still active after graceful stop (refusing to kill it)"
  fi
  runit_legacy_sv up "$svc_dir" >/dev/null 2>&1 || true
  die "legacy main daemon: /drain/retire returned HTTP ${code:-no-response} (body: $resp)"
}

# --- teardown / split helpers ----------------------------------------------

remove_failed_gen() { # $1 = gen
  local gen="$1"
  if [[ "$BACKEND" == systemd ]]; then
    run "$SYSTEMCTL_BIN" --user stop "$(unit_name "$gen")" || true
    run "$SYSTEMCTL_BIN" --user disable "$(unit_name "$gen")" || true
  else
    local svc; svc="$(unit_name "$gen")"
    runit_sv exit "$RUNIT_SVDIR/$svc" >/dev/null 2>&1 || true
    if [[ "$DRY_RUN" == 1 ]]; then
      log "dry-run: would unlink $RUNIT_SVDIR/$svc"
    else
      runit_priv rm -f "$RUNIT_SVDIR/$svc"
    fi
  fi
  if [[ "$DRY_RUN" == 1 ]]; then
    log "dry-run: would remove gens/$gen"
  else
    rm -rf "$ROOT/gens/$gen"
  fi
  log "gen $gen removed (failed generation stopped, disabled and deleted)"
}

# restore_main_split undoes bootstrap_from_main's m828 drop-in install after
# a failed first dsh generation.
restore_main_split() {
  local gen="$1"
  local dropin="$UNIT_DIR/multica-daemon.service.d/m828-single-runtime.conf"
  local backup="$dropin.pre-dsh-runtime.bak"
  if [[ -f "$backup" ]]; then
    cp "$backup" "$dropin"
    log "gen $gen failed: restored previous m828 drop-in from $backup"
  else
    rm -f "$dropin"
    log "gen $gen failed: removed m828 split drop-in (no previous drop-in backed up)"
  fi
  "$SYSTEMCTL_BIN" --user daemon-reload
  "$SYSTEMCTL_BIN" --user restart multica-daemon.service
  log "gen $gen failed: main multica-daemon.service restarted; dsh is back on the main daemon"
}

bootstrap_from_main() { # $1 = drain_seconds (dsh first split only)
  local drain_seconds="$1"
  local m828_src="${M828_SRC:-$(dirname "$UNIT_SRC")/m828-single-runtime.conf}"
  local main_drain="${MAIN_DRAIN_FILE:-$HOME/.multica/daemon-drain.json}"
  local port token
  [[ -f "$m828_src" ]] || die "m828 drop-in not found: $m828_src (set --unit-src / M828_SRC)"
  port="$(json_field "$main_drain" port || true)"
  token="$(json_field "$main_drain" token || true)"
  [[ -n "$port" && -n "$token" ]] || die "main daemon drain credential not found in $main_drain (pre-split main daemon not running a drain-capable binary?)"
  log "bootstrap: draining main multica-daemon.service (port $port) before the split"
  drain_begin_and_wait "$port" "$token" "multica-daemon.service" "$drain_seconds"
  mkdir -p "$UNIT_DIR/multica-daemon.service.d"
  local dropin="$UNIT_DIR/multica-daemon.service.d/m828-single-runtime.conf"
  if [[ -f "$dropin" ]]; then
    cp "$dropin" "$dropin.pre-dsh-runtime.bak"
    log "bootstrap: backed up existing m828 drop-in to $dropin.pre-dsh-runtime.bak"
  fi
  cp "$m828_src" "$dropin"
  "$SYSTEMCTL_BIN" --user daemon-reload
  "$SYSTEMCTL_BIN" --user restart multica-daemon.service
  log "bootstrap: main daemon drained, split applied, restarted without dsh"
}

# --- environment snapshot for the first main generation --------------------

# Emit KEY=VALUE tokens from a systemd Environment= line (shell-quoted).
emit_env_tokens() {
  local line="$1" kv
  eval "set -- $line" 2>/dev/null || return 0
  for kv in "$@"; do
    [[ "$kv" == *=* ]] && printf '%s\n' "$kv"
  done
}

snapshot_unit_env_systemd() { # effective env of legacy multica-daemon.service
  local pid token
  # Prefer the live process environment: it includes EnvironmentFile entries
  # and drop-ins exactly as the daemon sees them.
  pid="$("$SYSTEMCTL_BIN" --user show -p MainPID --value multica-daemon.service 2>/dev/null || true)"
  if [[ "$pid" =~ ^[0-9]+$ ]] && (( pid > 1 )) && [[ -r "/proc/$pid/environ" ]]; then
    tr '\0' '\n' < "/proc/$pid/environ" | grep -E '^[A-Za-z_][A-Za-z0-9_]*=' || true
  fi
  # Also read Environment= from the unit and its drop-ins (covers a stopped
  # unit or a stub systemctl in tests).
  token="$("$SYSTEMCTL_BIN" --user show -p Environment --value multica-daemon.service 2>/dev/null || true)"
  [[ -n "$token" ]] && emit_env_tokens "$token"
  local f
  for f in "$UNIT_DIR"/multica-daemon.service.d/*.conf; do
    [[ -f "$f" ]] || continue
    while IFS= read -r line; do
      emit_env_tokens "$line"
    done < <(sed -n 's/^[[:space:]]*Environment=//p' "$f")
  done
}

# Write per-gen environment from the inherited predecessor env, current
# passthrough vars and rollout-owned keys.
write_gen_env() { # $1 gen, $2 gen_dir, $3 prev_env_file, $4 peer_list, $5 singular_id, $6 singular_port, $7 daemon_id
  local gen="$1" gen_dir="$2" prev_env="$3" peer_list="$4" s_id="$5" s_port="$6" daemon_id="$7"
  local passthrough="MULTICA_WORKSPACES_ROOT TMPDIR MULTICA_AGENT_TEMP_BASE MULTICA_DSH_PATH DSH_HOME MOCT_BASE_URL MOCT_AGENT_TOKENS_FILE POWERCONTEXT_BASE_URL POWERCONTEXT_TOKEN MEMORY_SHADOW MULTICA_COWORKTREE MULTICA_SHARED_CACHE_ROOT MULTICA_SHARED_PNPM_STORE GOCACHE GOMODCACHE XDG_CACHE_HOME npm_config_cache BUN_INSTALL_CACHE_DIR PLAYWRIGHT_BROWSERS_PATH PNPM_HOME npm_config_store_dir MULTICA_SERVER_URL MULTICA_DAEMON_DEVICE_NAME MULTICA_AGENT_RUNTIME_NAME FREEBUFF_RUNTIME_DIR FREEBUFF_PROFILES_DIR HOME XDG_RUNTIME_DIR"
  local inherit_re='^(PATH|MULTICA_DAEMON_GENERATION|MULTICA_DAEMON_ID|MULTICA_DRAIN_CONTROL_FILE|MESSAGE_SINK|MULTICA_DAEMON_AUTO_RELOAD|MULTICA_DAEMON_AUTO_UPDATE|MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID|MULTICA_DAEMON_PREDECESSOR_ADDR|MULTICA_DAEMON_PREDECESSOR_PEERS)='
  # runit gens get HOME/PATH/caches/TMPDIR from the multica-gens supervisor;
  # the env file is exported over it, so nothing from the ctl shell may leak in.
  if [[ "$BACKEND" == runit ]]; then
    inherit_re="$inherit_re|^($(printf '%s' "$passthrough" | tr ' ' '|'))="
    passthrough=""
  fi
  if [[ "$FLAVOR" == dsh || "$PROVIDERS_SET" == 1 ]]; then
    inherit_re="$inherit_re|^MULTICA_DAEMON_PROVIDERS="
  fi
  if [[ "$EXCLUDE_SET" == 1 ]]; then
    inherit_re="$inherit_re|^MULTICA_DAEMON_EXCLUDE_PROVIDERS="
  fi
  if [[ "$DAEMON_ARGS_SET" == 1 ]]; then
    inherit_re="$inherit_re|^MULTICA_DAEMON_EXTRA_ARGS="
  fi
  local v inherited_ws="" inherited_path=""
  for v in $passthrough; do
    [[ -n "${!v:-}" ]] && inherit_re="$inherit_re|^${v}="
  done
  if [[ -n "$prev_env" && -f "$prev_env" ]]; then
    inherited_ws="$(sed -n 's/^MULTICA_WORKSPACES_ROOT=//p' "$prev_env" | tail -n1)"
    inherited_path="$(sed -n 's/^PATH=//p' "$prev_env" | tail -n1)"
  fi
  [[ "$BACKEND" == runit || -n "${MULTICA_WORKSPACES_ROOT:-}" || -n "$inherited_ws" ]] || log "warning: MULTICA_WORKSPACES_ROOT unset in ctl environment; generation will use its per-profile default (check this is intended)" >&2
  {
    if [[ -n "$prev_env" && -f "$prev_env" ]]; then
      grep -vE "$inherit_re" "$prev_env" || true
    fi
    if [[ "$BACKEND" != runit ]]; then printf 'PATH=%s\n' "${inherited_path:-$PATH}"; fi
    for v in $passthrough; do
      [[ -n "${!v:-}" ]] && printf '%s=%s\n' "$v" "${!v}"
    done
    if [[ "$FLAVOR" == dsh ]]; then
      printf 'MULTICA_DAEMON_PROVIDERS=dsh\n'
    elif [[ "$PROVIDERS_SET" == 1 && -n "$PROVIDERS" ]]; then
      printf 'MULTICA_DAEMON_PROVIDERS=%s\n' "$PROVIDERS"
    fi
    if [[ "$EXCLUDE_SET" == 1 && -n "$EXCLUDE_PROVIDERS" ]]; then
      printf 'MULTICA_DAEMON_EXCLUDE_PROVIDERS=%s\n' "$EXCLUDE_PROVIDERS"
    fi
    if [[ "$DAEMON_ARGS_SET" == 1 && -n "$DAEMON_ARGS" ]]; then
      printf 'MULTICA_DAEMON_EXTRA_ARGS=%s\n' "$DAEMON_ARGS"
    fi
    printf 'MULTICA_DAEMON_GENERATION=%s\n' "$gen"
    printf 'MULTICA_DAEMON_ID=%s\n' "$daemon_id"
    printf 'MULTICA_DRAIN_CONTROL_FILE=%s\n' "$gen_dir/daemon-drain.json"
    [[ -n "$MESSAGE_SINK_VAL" ]] && printf 'MESSAGE_SINK=%s\n' "$MESSAGE_SINK_VAL"
    printf 'MULTICA_DAEMON_AUTO_RELOAD=false\n'
    printf 'MULTICA_DAEMON_AUTO_UPDATE=false\n'
    if [[ -n "$peer_list" ]]; then
      printf 'MULTICA_DAEMON_PREDECESSOR_PEERS=%s\n' "$peer_list"
    fi
    if [[ -n "$s_id" && -n "$s_port" ]]; then
      printf 'MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=%s\n' "$s_id"
      printf 'MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:%s\n' "$s_port"
    fi
    if [[ -n "$EXTRA_ENV_FILE" && -f "$EXTRA_ENV_FILE" ]]; then
      cat "$EXTRA_ENV_FILE"
    fi
  } > "$gen_dir/env"
  # The env file can carry secrets (e.g. POWERCONTEXT_TOKEN passthrough).
  chmod 600 "$gen_dir/env"
}

seed_profile_config() { # $1 = profile_dir
  local profile_dir="$1" c
  [[ -f "$profile_dir/config.json" ]] && return 0
  local cands=(
    "${RUNTIME_PROFILE_CONFIG_SRC:-}"
    "${DSH_RUNTIME_PROFILE_CONFIG_SRC:-}"
    "${MULTICA_DAEMON_PROFILE_CONFIG_SRC:-}"
    "${RUNIT_HOME:+$RUNIT_HOME/.multica/config.json}"
    "${RUNIT_HOME:+$RUNIT_HOME/.multica/profiles/z/config.json}"
    "/mnt/workspace/mmx/home/.multica/config.json"
    "/mnt/workspace/mmx/home/.multica/profiles/z/config.json"
    "$HOME/.multica/config.json"
    "$HOME/.multica/profiles/z/config.json"
  )
  for c in "${cands[@]}"; do
    [[ -n "$c" && -f "$c" ]] || continue
    cp "$c" "$profile_dir/config.json"
    chmod 600 "$profile_dir/config.json"
    return 0
  done
  return 0
}

# Collect every active predecessor generation < gen into peer_list
# ("id@127.0.0.1:port,..."), singular newest peer, and the newest unretired
# generation as the only retire target (re-retiring N-2 hits errDrainBusy).
collect_predecessors() { # $1 = target gen, $2 = legacy_active (0/1), $3 = legacy drain body
  local gen="$1" legacy_active="$2" legacy_body="$3"
  PEER_LIST=""
  SINGULAR_ID=""
  SINGULAR_PORT=""
  RETIRE_TARGET=""
  ACTIVE_COUNT=0
  local a a_id a_port l_id l_port body
  ACTIVE_GENS=""
  if [[ "$DRY_RUN" == 1 ]]; then
    PREV_GEN="$(latest_gen_below "$gen" || true)"
    if [[ -n "$PREV_GEN" ]]; then
      body="$ROOT/gens/$PREV_GEN/daemon-drain.json"
      a_id="$(json_field "$body" instance_id || true)"
      a_port="$(json_field "$body" port || true)"
      if [[ -n "$a_id" && -n "$a_port" ]]; then
        PEER_LIST="$a_id@127.0.0.1:$a_port"
        SINGULAR_ID="$a_id"; SINGULAR_PORT="$a_port"
      fi
      [[ -f "$ROOT/gens/$PREV_GEN/retired" ]] || RETIRE_TARGET="$PREV_GEN"
    fi
    return 0
  fi
  ACTIVE_GENS="$(active_gens_below "$gen" | sort -n || true)"
  for a in $ACTIVE_GENS; do
    ACTIVE_COUNT=$(( ACTIVE_COUNT + 1 ))
    body="$ROOT/gens/$a/daemon-drain.json"
    a_id="$(json_field "$body" instance_id || true)"
    a_port="$(json_field "$body" port || true)"
    if [[ -n "$a_id" && -n "$a_port" ]]; then
      if [[ -n "$PEER_LIST" ]]; then PEER_LIST="$PEER_LIST,$a_id@127.0.0.1:$a_port"; else PEER_LIST="$a_id@127.0.0.1:$a_port"; fi
      SINGULAR_ID="$a_id"; SINGULAR_PORT="$a_port"
    fi
    if [[ ! -f "$ROOT/gens/$a/retired" ]]; then RETIRE_TARGET="$a"; fi
  done
  if [[ -n "$ACTIVE_GENS" ]]; then PREV_GEN="$(printf '%s\n' "$ACTIVE_GENS" | tail -n1)"; else PREV_GEN=""; fi
  if [[ "$legacy_active" == 1 ]]; then
    l_id="$(json_text_field "$legacy_body" instance_id || true)"
    l_port="$(json_text_field "$legacy_body" port || true)"
    if [[ -n "$l_id" && -n "$l_port" ]]; then
      if [[ -n "$PEER_LIST" ]]; then PEER_LIST="$PEER_LIST,$l_id@127.0.0.1:$l_port"; else PEER_LIST="$l_id@127.0.0.1:$l_port"; fi
      SINGULAR_ID="$l_id"; SINGULAR_PORT="$l_port"
      ACTIVE_COUNT=$(( ACTIVE_COUNT + 1 ))
    fi
    RETIRE_TARGET="legacy"
  fi
}

# --- rollout ---------------------------------------------------------------

cmd_rollout() {
  local gen="" binary="" sha="" wait_seconds=120 drain_seconds=1800 from_main=0
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --binary) binary="${2:?--binary needs a path}"; shift 2 ;;
      --sha) sha="${2:?--sha needs a value}"; shift 2 ;;
      --wait-seconds) wait_seconds="${2:?--wait-seconds needs a value}"; shift 2 ;;
      --drain-seconds) drain_seconds="${2:?--drain-seconds needs a value}"; shift 2 ;;
      --dry-run) DRY_RUN=1; shift ;;
      --from-main) from_main=1; shift ;;
      --force) FORCE=1; shift ;;
      [0-9]*) gen="$1"; shift ;;
      *) die "unknown rollout argument: $1 (usage: rollout <gen> --binary <path> [--sha <sha>] [--from-main] [--force] [--dry-run])" ;;
    esac
  done
  [[ "$gen" =~ ^[0-9]+$ ]] || die "rollout needs a numeric generation, e.g. rollout 2 --binary ./multica"
  [[ -n "$binary" && -f "$binary" ]] || die "--binary $binary: not a file"
  [[ -x "$binary" ]] || die "--binary $binary: not executable"
  if [[ "$BACKEND" == systemd ]]; then
    [[ -f "$UNIT_SRC" ]] || die "unit template not found: $UNIT_SRC (set --unit-src)"
  else
    [[ -n "$RUNIT_SVDIR" ]] || die "--svdir (or RUNIT_SVDIR) is required for the runit backend"
  fi
  if [[ "$from_main" == 1 && "$FLAVOR" != dsh ]]; then
    die "--from-main is only valid for --flavor dsh"
  fi
  if [[ -z "$sha" ]]; then
    sha="$(uname -m)-$(cksum "$binary" | awk '{print $1"-"$2}')"
  fi
  [[ "$sha" =~ ^[A-Za-z0-9._-]+$ ]] || die "unsafe --sha value: $sha"

  local gen_dir="$ROOT/gens/$gen" release_dir="$ROOT/releases/$sha"
  local profile_dir; profile_dir="$(daemon_home)/.multica/profiles/${PROFILE_PREFIX}${gen}"
  local prev_gen="" legacy_active=0 legacy_drain_body=""
  local peer_list="" singular_id="" singular_port="" retire_target=""
  local active_gens="" active_count=0

  if [[ "$DRY_RUN" == 1 ]]; then
    prev_gen="$(latest_gen_below "$gen" || true)"
  else
    # Re-running an already-active generation would repoint its release
    # symlink and env underneath the live daemon: refuse up front.
    if gen_is_active "$gen"; then
      die "refusing rollout: gen $gen ($(unit_name "$gen")) is already active; pick the next generation number (see: $PREFIX status)"
    fi
    active_gens="$(active_gens_below "$gen" | sort -n || true)"
    for _ in $active_gens; do active_count=$(( active_count + 1 )); done
    if [[ "$FLAVOR" == main && -z "$active_gens" ]] && legacy_main_active; then
      legacy_active=1
      legacy_drain_body="$(legacy_drain_body)"
      if [[ -n "$(json_text_field "$legacy_drain_body" instance_id || true)" && -n "$(json_text_field "$legacy_drain_body" port || true)" ]]; then
        active_count=$(( active_count + 1 ))
      fi
    fi
    if (( active_count >= MAX_CONCURRENT_GENS )) && [[ "$FORCE" != 1 ]]; then
      die "refusing rollout: $active_count generations active below gen $gen (MAX_CONCURRENT_GENS=$MAX_CONCURRENT_GENS); retire or remove the extras first, or pass --force (see: $PREFIX status)"
    fi
    if [[ "$from_main" == 1 && ( -n "$active_gens" || "$legacy_active" == 1 ) ]]; then
      die "--from-main needs no active generation (gen ${active_gens:-legacy main} active; use a plain rollout)"
    fi
  fi

  if [[ "$legacy_active" == 1 || "$DRY_RUN" == 1 ]]; then
    : # dry runs stay side-effect free
  fi

  collect_predecessors "$gen" "$legacy_active" "$legacy_drain_body"
  peer_list="$PEER_LIST"; singular_id="$SINGULAR_ID"; singular_port="$SINGULAR_PORT"; retire_target="$RETIRE_TARGET"
  if [[ "$DRY_RUN" == 1 ]]; then prev_gen="$PREV_GEN"; fi

  local daemon_id; daemon_id="$(shared_daemon_id)"
  local pred_flat="${active_gens//$'\n'/ }"; pred_flat="${pred_flat% }"
  local legacy_note=""; [[ "$legacy_active" == 1 ]] && legacy_note=", legacy main"
  log "rollout gen $gen: flavor=$FLAVOR backend=$BACKEND sha=$sha binary=$binary daemon_id=$daemon_id predecessors=${pred_flat:-none}${legacy_note} retire=${retire_target:-none} peers=${peer_list:-none}"
  if [[ "$DRY_RUN" == 1 ]]; then
    run mkdir -p "$release_dir" "$gen_dir" "$profile_dir"
    if [[ "$BACKEND" == systemd ]]; then run mkdir -p "$UNIT_DIR"; fi
    local from_main_note=""; [[ "$from_main" == 1 ]] && from_main_note=", drain main + apply m828 split first"
    if [[ "$BACKEND" == runit ]]; then
      local sup="no" env_ok="unset" leg_ok="n/a"
      runit_svdir_is_supervised && sup="yes"
      if [[ -n "$RUNIT_ENV_FILE" ]]; then
        if [[ -r "$RUNIT_ENV_FILE" ]]; then env_ok="yes"; else env_ok="no"; fi
      fi
      if legacy_main_active; then
        if runit_legacy_sv_is_controllable; then leg_ok="yes"; else leg_ok="no"; fi
      fi
      log "dry-run: runit config svdir=$RUNIT_SVDIR svdir_supervised=$sup legacy_svdir=$(runit_legacy_svdir) legacy_sv_controllable=$leg_ok user=${RUNIT_USER:-$(id -un)} home=${RUNIT_HOME:-inherit} env_file=${RUNIT_ENV_FILE:-none} env_file_readable=$env_ok daemon_args=${DAEMON_ARGS:-none}"
    fi
    log "dry-run: would stage $release_dir/multica, seed $profile_dir/config.json, point gens/$gen/current at it, write gens/$gen/env, install+start gen $gen${from_main_note}, retire ${retire_target:-none}"
    return 0
  fi

  # One rollout at a time: a second concurrent rollout would race the
  # predecessor pick and could retire the wrong generation.
  mkdir -p "$ROOT"
  command -v flock >/dev/null 2>&1 || die "flock not found; refusing to rollout without the rollout lock"
  exec 9>"$ROOT/.rollout.lock"
  flock -n 9 || die "another $PREFIX rollout holds $ROOT/.rollout.lock; refusing concurrent rollout"

  # Recheck under the lock: the unit may have been started between the
  # up-front refusal above and lock acquisition.
  if gen_is_active "$gen"; then
    die "refusing rollout: gen $gen ($(unit_name "$gen")) is already active; pick the next generation number (see: $PREFIX status)"
  fi
  active_gens="$(active_gens_below "$gen" | sort -n || true)"
  legacy_active=0
  legacy_drain_body=""
  if [[ "$FLAVOR" == main && -z "$active_gens" ]] && legacy_main_active; then
    legacy_active=1
    legacy_drain_body="$(legacy_drain_body)"
  fi
  collect_predecessors "$gen" "$legacy_active" "$legacy_drain_body"
  active_count="$ACTIVE_COUNT"
  peer_list="$PEER_LIST"; singular_id="$SINGULAR_ID"; singular_port="$SINGULAR_PORT"; retire_target="$RETIRE_TARGET"
  prev_gen="$PREV_GEN"
  if (( active_count >= MAX_CONCURRENT_GENS )) && [[ "$FORCE" != 1 ]]; then
    die "refusing rollout: $active_count generations active below gen $gen (MAX_CONCURRENT_GENS=$MAX_CONCURRENT_GENS: $(printf '%s' "$active_gens" | tr '\n' ' ')); retire or remove the extras first, or pass --force (see: $PREFIX status)"
  fi
  pred_flat="${active_gens//$'\n'/ }"; pred_flat="${pred_flat% }"
  legacy_note=""; [[ "$legacy_active" == 1 ]] && legacy_note=", legacy main"
  log "gen $gen rolling out (active predecessors: ${pred_flat:-none}${legacy_note})"

  # Fail closed on runit BEFORE staging/starting a successor so an
  # unsupervised svdir, unreadable env file or denied legacy supervise/ never
  # leaves both daemons running.
  if [[ "$BACKEND" == runit ]]; then
    preflight_runit "$legacy_active"
  fi

  mkdir -p "$release_dir" "$gen_dir" "$profile_dir"
  [[ "$BACKEND" == systemd ]] && mkdir -p "$UNIT_DIR"
  seed_profile_config "$profile_dir"
  if [[ ! -e "$release_dir/multica" ]]; then
    cp "$binary" "$release_dir/multica.tmp.$$"
    chmod 0555 "$release_dir/multica.tmp.$$"
    mv "$release_dir/multica.tmp.$$" "$release_dir/multica"
  fi
  ln -sfn "../../releases/$sha" "$gen_dir/current"

  # Environment base: predecessor generation env when one exists, else the
  # legacy main service's effective environment for the first main gen.
  local base_env=""
  if [[ -n "$prev_gen" && -f "$ROOT/gens/$prev_gen/env" ]]; then
    base_env="$ROOT/gens/$prev_gen/env"
  elif [[ "$FLAVOR" == main && "$legacy_active" == 1 ]]; then
    base_env="$ROOT/.env-base.$$"
    : > "$base_env"
    # runit gens inherit the multica-gens supervisor's environment instead.
    if [[ "$BACKEND" == systemd ]]; then
      snapshot_unit_env_systemd > "$base_env"
    fi
  elif [[ -n "$prev_gen" && ! -f "$ROOT/gens/$prev_gen/env" ]]; then
    log "warning: predecessor gens/$prev_gen/env missing; starting without inherited environment" >&2
  fi

  write_gen_env "$gen" "$gen_dir" "$base_env" "$peer_list" "$singular_id" "$singular_port" "$daemon_id"
  if [[ -n "$base_env" && "$base_env" != "$ROOT/gens/$prev_gen/env" ]]; then rm -f "$base_env"; fi

  # First dsh split: drain main + apply m828 BEFORE the successor exists.
  if [[ "$FLAVOR" == dsh && "$from_main" == 1 ]]; then
    bootstrap_from_main "$drain_seconds"
  fi

  # Start the successor.
  if [[ "$BACKEND" == systemd ]]; then
    local unit_base; unit_base="$(basename "$UNIT_SRC")"
    if ! cmp -s "$UNIT_SRC" "$UNIT_DIR/$unit_base" 2>/dev/null; then
      cp "$UNIT_SRC" "$UNIT_DIR/$unit_base"
    fi
    "$SYSTEMCTL_BIN" --user daemon-reload
    "$SYSTEMCTL_BIN" --user enable "$(unit_name "$gen")"
    "$SYSTEMCTL_BIN" --user start "$(unit_name "$gen")"
  else
    write_runit_service "$gen"
  fi

  # Wait for the successor's drain credential + a live health endpoint
  # before touching any predecessor.
  local drain_file="$gen_dir/daemon-drain.json" port="" deadline=$(( SECONDS + wait_seconds ))
  while (( SECONDS < deadline )); do
    port="$(json_field "$drain_file" port || true)"
    [[ -n "$port" ]] && break
    sleep 1
  done
  if [[ -z "$port" ]]; then
    remove_failed_gen "$gen"
    [[ "$FLAVOR" == dsh && "$from_main" == 1 ]] && restore_main_split "$gen"
    die "gen $gen published no drain credential within ${wait_seconds}s; failed generation removed, predecessor left running"
  fi
  if ! wait_for_health "$port" "$wait_seconds"; then
    remove_failed_gen "$gen"
    [[ "$FLAVOR" == dsh && "$from_main" == 1 ]] && restore_main_split "$gen"
    die "gen $gen never reported status running on 127.0.0.1:$port within ${wait_seconds}s; failed generation removed, predecessor left running"
  fi
  log "gen $gen healthy (status running) on 127.0.0.1:$port"

  # Retire only the newest unretired active predecessor; older generations
  # already draining keep draining on their own.
  if [[ "$retire_target" == legacy ]]; then
    if [[ "$BACKEND" == systemd ]]; then
      retire_systemd_legacy_main "$legacy_drain_body" "$drain_seconds"
    else
      retire_runit_legacy_main "$legacy_drain_body" "$drain_seconds"
    fi
    log "legacy main daemon retired; gen $gen is now the $FLAVOR runtime"
  elif [[ -n "$retire_target" ]]; then
    if [[ "$BACKEND" == systemd ]]; then
      retire_systemd_gen "$retire_target" "$drain_seconds"
    else
      retire_runit_gen "$retire_target" "$drain_seconds"
    fi
    log "gen $retire_target retired; gen $gen is now the $FLAVOR runtime"
  else
    log "no predecessor generation; gen $gen is now the $FLAVOR runtime"
  fi
}

cmd_status() {
  [[ -d "$ROOT/gens" ]] || { log "no generations under $ROOT"; return 0; }
  local d gen
  for d in "$ROOT"/gens/*/; do
    gen="$(basename "$d")"
    [[ "$gen" =~ ^[0-9]+$ ]] || continue
    local state="unknown"
    if [[ "$DRY_RUN" == 1 ]]; then
      state="dry-run"
    elif [[ "$BACKEND" == systemd ]]; then
      state="$("$SYSTEMCTL_BIN" --user is-active "$(unit_name "$gen")" 2>/dev/null || true)"
    else
      if gen_is_active "$gen"; then state="active"; else state="inactive"; fi
    fi
    local port instance did
    port="$(json_field "$d/daemon-drain.json" port || true)"; [[ -n "$port" ]] || port="-"
    instance="$(json_field "$d/daemon-drain.json" instance_id || true)"; [[ -n "$instance" ]] || instance="-"
    did="$(json_field "$d/daemon-drain.json" daemon_id || true)"; [[ -n "$did" ]] || did="-"
    printf 'gen %s\t%s\tport=%s\tdaemon_id=%s\tinstance_id=%s\n' "$gen" "$state" "$port" "$did" "$instance"
  done
}

cmd_next_gen() {
  printf '%s\n' $(( $(max_gen) + 1 ))
}

main() {
  local cmd="${1:-}"
  case "$cmd" in
    rollout) shift; cmd_rollout "$@" ;;
    status) cmd_status ;;
    next-gen) cmd_next_gen ;;
    *) die "usage: $(basename "$0") [--flavor main|dsh] [--backend systemd|runit] [--root DIR] <rollout <gen> --binary <path> [--sha <sha>] [--from-main] [--force] [--dry-run] | status | next-gen>" ;;
  esac
}

main "$@"
