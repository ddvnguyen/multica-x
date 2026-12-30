#!/usr/bin/env bash
# dsh-runtime-ctl — generational blue-green rollout for the dsh runtime
# daemon (M-916 S5b). Strictly the `dsh` provider: other providers stay on
# multica-daemon.service (see deploy/systemd/m828-single-runtime.conf).
#
#   dsh-runtime-ctl rollout <gen+1> --binary <multica-binary> [--sha <sha>]
#   dsh-runtime-ctl status
#
# Layout under ${DSH_RUNTIME_ROOT:-~/.multica/dsh-runtime}:
#   daemon.id                 shared per-machine daemon_id (all generations)
#   releases/<sha>/multica    immutable release binary (chmod 0555)
#   gens/<gen>/current        symlink -> ../../releases/<sha>
#   gens/<gen>/env            per-gen EnvironmentFile for the systemd unit
#   gens/<gen>/daemon-drain.json  per-gen drain credential (port/token/ids)
#
# Rollout never kills a daemon: it stages the new generation, starts it,
# waits for its health endpoint, then asks the predecessor to retire
# (POST /drain/retire — permanent claim barrier, finishes active tasks,
# exits 0 without deregistering). Pre-retire binaries fall back to the
# /drain/begin lease + a graceful `systemctl stop` once drained.
set -euo pipefail

ROOT="${DSH_RUNTIME_ROOT:-$HOME/.multica/dsh-runtime}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
UNIT_SRC="${DSH_RUNTIME_UNIT_SRC:-$SCRIPT_DIR/../deploy/systemd/multica-daemon-dsh@.service}"
UNIT_DIR="${SYSTEMD_USER_DIR:-$HOME/.config/systemd/user}"
SYSTEMCTL_BIN="${SYSTEMCTL_BIN:-systemctl}"
CURL_BIN="${CURL_BIN:-curl}"
DRY_RUN=0

log() { printf '%s\n' "$*"; }
die() { printf 'dsh-runtime-ctl: %s\n' "$*" >&2; exit 1; }

run() {
  if [[ "$DRY_RUN" == 1 ]]; then log "dry-run: $*"; else "$@"; fi
}

unit_name() { printf 'multica-daemon-dsh@%s.service' "$1"; }

# gen_is_active asks systemd (never the gens/ directory) whether a
# generation's unit is currently running.
gen_is_active() {
  local state
  state="$("$SYSTEMCTL_BIN" --user is-active "$(unit_name "$1")" 2>/dev/null || true)"
  [[ "$state" == "active" ]]
}

# disable_gen marks a generation's unit disabled so it cannot come back at
# its successor's reboot. Idempotent; a failure only warns (the caller may
# retry once the generation has exited).
disable_gen() {
  run "$SYSTEMCTL_BIN" --user disable "$(unit_name "$1")" \
    || log "warning: could not disable $(unit_name "$1") (disable it by hand)" >&2
}

# Extract a flat string/number field from the daemon's drain JSON with no
# jq dependency (the file is machine-written flat JSON).
json_field() {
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

shared_daemon_id() {
  local id_file="$ROOT/daemon.id"
  if [[ -s "$id_file" ]]; then cat "$id_file"; return; fi
  # Seed from the default profile's machine id so the generational daemon
  # registers the same daemon_id the main daemon already has.
  if [[ -s "$HOME/.multica/daemon.id" ]]; then
    mkdir -p "$ROOT"; cp "$HOME/.multica/daemon.id" "$id_file"; chmod 600 "$id_file"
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

# Active generations below a target, per systemd — NOT per gens/ directory.
# A failed rollout leaves its gen directory (and a previously enabled unit)
# behind; naming that dead gen as the next predecessor would strand the
# still-live older generation (the successor would neither spare its tasks
# nor be able to retire it).
active_gens_below() {
  local below="$1" d n state
  [[ -d "$ROOT/gens" ]] || return 0
  for d in "$ROOT"/gens/*/; do
    n="$(basename "$d")"
    [[ "$n" =~ ^[0-9]+$ ]] || continue
    (( n < below )) || continue
    state="$("$SYSTEMCTL_BIN" --user is-active "$(unit_name "$n")" 2>/dev/null || true)"
    [[ "$state" == "active" ]] && printf '%s\n' "$n"
  done
}

# remove_failed_gen tears down a generation that never became healthy:
# stop + disable its unit (so it cannot return at boot) and delete its gen
# directory, so the next rollout picks the still-active predecessor.
remove_failed_gen() {
  local gen="$1"
  run "$SYSTEMCTL_BIN" --user stop "$(unit_name "$gen")" || true
  run "$SYSTEMCTL_BIN" --user disable "$(unit_name "$gen")" || true
  if [[ "$DRY_RUN" == 1 ]]; then
    log "dry-run: would remove gens/$gen"
  else
    rm -rf "$ROOT/gens/$gen"
  fi
  log "gen $gen removed (failed generation stopped, disabled and deleted)"
}

# restore_main_split undoes bootstrap_from_main's m828 drop-in install after
# a failed first generation: put back the backed-up previous drop-in (or
# remove the split when there was none) and restart the main daemon so dsh
# is served again from multica-daemon.service.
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

# A successor is only "healthy" once /health reports status running —
# plain 200 also answers "starting" before registration, and retiring the
# predecessor then would leave a gap with nobody claiming.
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

# drain_begin_and_wait opens an expiring drain lease on a daemon and polls
# until it reports drained. Used for pre-retire binaries and for the
# --from-main bootstrap drain of the main daemon.
drain_begin_and_wait() {
  local port="$1" token="$2" unit="$3" drain_seconds="$4"
  local resp lease_token status
  local deadline=$(( SECONDS + drain_seconds ))
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "{\"actor\":\"dsh-runtime-ctl\",\"unit\":\"$unit\",\"timeout_seconds\":$drain_seconds}" \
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

wait_for_inactive() {
  local unit="$1" seconds="$2" state
  local deadline=$(( SECONDS + seconds ))
  while (( SECONDS < deadline )); do
    state="$("$SYSTEMCTL_BIN" --user is-active "$unit" 2>/dev/null || true)"
    [[ "$state" == "inactive" || "$state" == "failed" ]] && return 0
    sleep 1
  done
  return 1
}

# Retire the predecessor generation. Returns 0 when it is gone.
# The predecessor is disabled as soon as its retire is accepted — BEFORE
# waiting for it to exit — so a drain slower than --drain-seconds (which
# makes this function die) cannot bring the old generation back at boot
# while its successor is already serving.
retire_gen() {
  local gen="$1" drain_seconds="$2"
  local drain_file="$ROOT/gens/$gen/daemon-drain.json"
  local port token unit
  unit="$(unit_name "$gen")"
  port="$(json_field "$drain_file" port || true)"
  token="$(json_field "$drain_file" token || true)"
  if [[ -z "$port" || -z "$token" ]]; then
    log "gen $gen: no drain credential; stopping unit gracefully"
    run "$SYSTEMCTL_BIN" --user stop "$unit" || true
    disable_gen "$gen"
    return 0
  fi
  local body="{\"actor\":\"dsh-runtime-ctl\",\"unit\":\"$unit\"}"
  local resp code
  resp="$("$CURL_BIN" -sS --max-time 10 -X POST \
    -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
    -d "$body" -w $'\n%{http_code}' "http://127.0.0.1:$port/drain/retire" 2>/dev/null || true)"
  code="$(printf '%s' "$resp" | tail -n 1)"
  if [[ "$code" == "200" ]]; then
    log "gen $gen: retire accepted; disabling unit, then waiting for it to drain and exit 0"
    disable_gen "$gen"
    wait_for_inactive "$unit" "$drain_seconds" && return 0
    die "gen $gen did not exit within ${drain_seconds}s after retire (refusing to kill it; check its log)"
  fi
  if [[ "$code" != "404" ]]; then
    die "gen $gen: /drain/retire returned HTTP ${code:-no-response} (body: $resp)"
  fi
  # Pre-retire binary: fall back to the expiring drain lease, poll until
  # drained, then a graceful stop (systemd TimeoutStopSec applies).
  log "gen $gen: no /drain/retire on this binary; falling back to /drain/begin"
  drain_begin_and_wait "$port" "$token" "$unit" "$drain_seconds"
  # Drained under the lease: disable now, so even a stop that never
  # completes cannot resurrect this generation at boot.
  disable_gen "$gen"
  run "$SYSTEMCTL_BIN" --user stop "$unit" || true
  wait_for_inactive "$unit" "$drain_seconds" && return 0
  die "gen $gen still active after graceful stop (refusing to kill it)"
}

# bootstrap_from_main performs the FIRST split in the only safe order:
# drain the main daemon (its dsh tasks finish on the main daemon), apply
# the m828 split drop-in, restart the main daemon (now without dsh), and
# only then may the caller start gen 1. Starting gen 1 first would let it
# register the shared runtime row and orphan-fail the main daemon's live
# dsh tasks.
bootstrap_from_main() {
  local drain_seconds="$1"
  local m828_src="${M828_SRC:-$(dirname "$UNIT_SRC")/m828-single-runtime.conf}"
  local main_drain="${MAIN_DRAIN_FILE:-$HOME/.multica/daemon-drain.json}"
  local port token
  [[ -f "$m828_src" ]] || die "m828 drop-in not found: $m828_src (set M828_SRC)"
  port="$(json_field "$main_drain" port || true)"
  token="$(json_field "$main_drain" token || true)"
  [[ -n "$port" && -n "$token" ]] || die "main daemon drain credential not found in $main_drain (pre-split main daemon not running a drain-capable binary?)"
  log "bootstrap: draining main multica-daemon.service (port $port) before the split"
  drain_begin_and_wait "$port" "$token" "multica-daemon.service" "$drain_seconds"
  mkdir -p "$UNIT_DIR/multica-daemon.service.d"
  # Back up any previous drop-in so a gen-1 health failure can restore the
  # pre-split state exactly (restore_main_split); overwriting it blind
  # would leave dsh with no serving daemon at all.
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
      [0-9]*) gen="$1"; shift ;;
      *) die "unknown rollout argument: $1 (usage: rollout <gen> --binary <path> [--sha <sha>] [--from-main] [--dry-run])" ;;
    esac
  done
  [[ "$gen" =~ ^[0-9]+$ ]] || die "rollout needs a numeric generation, e.g. rollout 2 --binary ./multica"
  [[ -n "$binary" && -f "$binary" ]] || die "--binary $binary: not a file"
  [[ -x "$binary" ]] || die "--binary $binary: not executable"
  [[ -f "$UNIT_SRC" ]] || die "unit template not found: $UNIT_SRC (set DSH_RUNTIME_UNIT_SRC)"
  if [[ -z "$sha" ]]; then
    sha="$(uname -m)-$(cksum "$binary" | awk '{print $1"-"$2}')"
  fi
  [[ "$sha" =~ ^[A-Za-z0-9._-]+$ ]] || die "unsafe --sha value: $sha"

  local gen_dir="$ROOT/gens/$gen" release_dir="$ROOT/releases/$sha"
  local profile_dir="$HOME/.multica/profiles/dsh-gen$gen"
  local prev_gen prev_instance="" prev_port="" daemon_id
  # Predecessor = the ACTIVE generation below the target (systemd truth),
  # never merely the newest gens/ directory: a failed earlier rollout
  # leaves a dead gen dir behind, and naming it would strand the live one.
  # Two actives mean an earlier rollout already went wrong — refuse rather
  # than guess. Dry runs stay side-effect free (no systemctl calls) and
  # plan against the newest gen directory instead.
  if [[ "$DRY_RUN" == 1 ]]; then
    prev_gen="$(latest_gen_below "$gen" || true)"
  else
    # Re-running an already-active generation would repoint its release
    # symlink and env underneath the live daemon, and a health failure
    # would stop and delete it. Generations are monotonic: refuse up
    # front, before anything is staged.
    if gen_is_active "$gen"; then
      die "refusing rollout: gen $gen ($(unit_name "$gen")) is already active; pick the next generation number (see: dsh-runtime-ctl status)"
    fi
    local active_gens active_count=0 a
    active_gens="$(active_gens_below "$gen" || true)"
    for a in $active_gens; do active_count=$(( active_count + 1 )); done
    if (( active_count > 1 )); then
      die "refusing rollout: $active_count generations active below gen $gen ($(printf '%s' "$active_gens" | tr '\n' ' ')); retire or remove the extras first (see: dsh-runtime-ctl status)"
    fi
    prev_gen="$active_gens"
    if [[ -z "$prev_gen" && -n "$(latest_gen_below "$gen" || true)" ]]; then
      log "warning: generation directories exist below gen $gen but none is active; dead generations are ignored as predecessors"
    fi
  fi
  if [[ "$from_main" == 1 && -n "$prev_gen" ]]; then
    die "--from-main needs no active generation (gen $prev_gen active; use a plain rollout)"
  fi
  if [[ -n "$prev_gen" ]]; then
    prev_instance="$(json_field "$ROOT/gens/$prev_gen/daemon-drain.json" instance_id || true)"
    prev_port="$(json_field "$ROOT/gens/$prev_gen/daemon-drain.json" port || true)"
  fi
  daemon_id="$(shared_daemon_id)"

  log "rollout gen $gen: sha=$sha binary=$binary daemon_id=$daemon_id predecessor=${prev_gen:-none}"
  if [[ "$DRY_RUN" == 1 ]]; then
    run mkdir -p "$release_dir" "$gen_dir" "$UNIT_DIR" "$profile_dir"
    log "dry-run: would stage $release_dir/multica, seed $profile_dir/config.json, point gens/$gen/current at it, write gens/$gen/env, install+enable unit, start $(unit_name "$gen")${from_main:+, drain main + apply m828 split first}, retire gen ${prev_gen:-none}"
    return 0
  fi

  # One rollout at a time: a second concurrent rollout would race the
  # predecessor pick and could retire the wrong generation.
  mkdir -p "$ROOT"
  command -v flock >/dev/null 2>&1 || die "flock not found; refusing to rollout without the rollout lock"
  exec 9>"$ROOT/.rollout.lock"
  flock -n 9 || die "another dsh-runtime-ctl rollout holds $ROOT/.rollout.lock; refusing concurrent rollout"

  # Recheck under the lock: the unit may have been started between the
  # up-front refusal above and lock acquisition.
  if gen_is_active "$gen"; then
    die "refusing rollout: gen $gen ($(unit_name "$gen")) is already active; pick the next generation number (see: dsh-runtime-ctl status)"
  fi

  # Immutable release snapshot + per-gen current symlink. The per-gen
  # profile needs the default profile's config.json (auth token) or the
  # daemon starts unauthenticated, so seed it once.
  mkdir -p "$release_dir" "$gen_dir" "$UNIT_DIR" "$profile_dir"
  local src_config="${DSH_RUNTIME_PROFILE_CONFIG_SRC:-$HOME/.multica/config.json}"
  if [[ -f "$src_config" && ! -f "$profile_dir/config.json" ]]; then
    cp "$src_config" "$profile_dir/config.json"
    chmod 600 "$profile_dir/config.json"
  fi
  if [[ ! -e "$release_dir/multica" ]]; then
    cp "$binary" "$release_dir/multica.tmp.$$"
    chmod 0555 "$release_dir/multica.tmp.$$"
    mv "$release_dir/multica.tmp.$$" "$release_dir/multica"
  fi
  ln -sfn "../../releases/$sha" "$gen_dir/current"

  # Per-gen environment: dsh-only provider split, per-gen drain file,
  # shared machine daemon_id, predecessor hand-over (instance id AND the
  # address the successor probes before reporting it alive), plus the
  # main daemon's runtime environment passed through from this process —
  # a bare unit would fall back to per-profile workspaces under $HOME and
  # an empty PATH. Run the ctl from an environment carrying the same
  # MULTICA_* / cache vars as multica-daemon.service (or point
  # DSH_RUNTIME_EXTRA_ENV at a file with them; it is appended verbatim).
  local passthrough="MULTICA_WORKSPACES_ROOT TMPDIR MULTICA_AGENT_TEMP_BASE MULTICA_DSH_PATH DSH_HOME MOCT_BASE_URL MOCT_AGENT_TOKENS_FILE POWERCONTEXT_BASE_URL POWERCONTEXT_TOKEN MEMORY_SHADOW MULTICA_COWORKTREE MULTICA_SHARED_CACHE_ROOT MULTICA_SHARED_PNPM_STORE GOCACHE GOMODCACHE XDG_CACHE_HOME npm_config_cache BUN_INSTALL_CACHE_DIR PLAYWRIGHT_BROWSERS_PATH PNPM_HOME npm_config_store_dir MULTICA_SERVER_URL MULTICA_DAEMON_DEVICE_NAME MULTICA_AGENT_RUNTIME_NAME FREEBUFF_RUNTIME_DIR FREEBUFF_PROFILES_DIR"
  local v
  # Inherit every key from the predecessor's env file first, then override
  # the keys this rollout owns. A bare SSH/Komodo shell carries none of the
  # daemon's runtime vars (MULTICA_WORKSPACES_ROOT, MOCT_BASE_URL,
  # POWERCONTEXT_TOKEN, DSH_HOME, ...); without inheritance a rollout from
  # that shell would drop them from the new generation. Keys explicitly set
  # in the caller's env still win over inherited values.
  local inherit_re='^(PATH|MULTICA_DAEMON_PROVIDERS|MULTICA_DAEMON_GENERATION|MULTICA_DAEMON_ID|MULTICA_DRAIN_CONTROL_FILE|MESSAGE_SINK|MULTICA_DAEMON_AUTO_RELOAD|MULTICA_DAEMON_AUTO_UPDATE|MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID|MULTICA_DAEMON_PREDECESSOR_ADDR)='
  for v in $passthrough; do
    [[ -n "${!v:-}" ]] && inherit_re="$inherit_re|^${v}="
  done
  local prev_env="" inherited_ws="" inherited_path=""
  if [[ -n "$prev_gen" && -f "$ROOT/gens/$prev_gen/env" ]]; then
    prev_env="$ROOT/gens/$prev_gen/env"
    inherited_ws="$(sed -n 's/^MULTICA_WORKSPACES_ROOT=//p' "$prev_env" | tail -n1)"
    inherited_path="$(sed -n 's/^PATH=//p' "$prev_env" | tail -n1)"
  fi
  [[ -n "${MULTICA_WORKSPACES_ROOT:-}" || -n "$inherited_ws" ]] || log "warning: MULTICA_WORKSPACES_ROOT unset in ctl environment; generation will use its per-profile default (check this is intended)" >&2
  {
    if [[ -n "$prev_env" ]]; then
      grep -vE "$inherit_re" "$prev_env" || true
    fi
    printf 'PATH=%s\n' "${inherited_path:-$PATH}"
    for v in $passthrough; do
      [[ -n "${!v:-}" ]] && printf '%s=%s\n' "$v" "${!v}"
    done
    printf 'MULTICA_DAEMON_PROVIDERS=dsh\n'
    printf 'MULTICA_DAEMON_GENERATION=%s\n' "$gen"
    printf 'MULTICA_DAEMON_ID=%s\n' "$daemon_id"
    printf 'MULTICA_DRAIN_CONTROL_FILE=%s\n' "$gen_dir/daemon-drain.json"
    printf 'MESSAGE_SINK=dsh\n'
    printf 'MULTICA_DAEMON_AUTO_RELOAD=false\n'
    printf 'MULTICA_DAEMON_AUTO_UPDATE=false\n'
    if [[ -n "$prev_instance" ]]; then
      printf 'MULTICA_DAEMON_PREDECESSOR_INSTANCE_ID=%s\n' "$prev_instance"
      [[ -n "$prev_port" ]] && printf 'MULTICA_DAEMON_PREDECESSOR_ADDR=127.0.0.1:%s\n' "$prev_port"
    fi
    if [[ -n "${DSH_RUNTIME_EXTRA_ENV:-}" && -f "$DSH_RUNTIME_EXTRA_ENV" ]]; then
      cat "$DSH_RUNTIME_EXTRA_ENV"
    fi
  } > "$gen_dir/env"
  # The env file can carry secrets (e.g. POWERCONTEXT_TOKEN passthrough).
  chmod 600 "$gen_dir/env"

  # First split ever: drain main + apply m828 BEFORE the successor exists.
  [[ "$from_main" == 1 ]] && bootstrap_from_main "$drain_seconds"

  # Install (or refresh) the template unit, enable it for reboot survival,
  # then start the generation.
  if ! cmp -s "$UNIT_SRC" "$UNIT_DIR/multica-daemon-dsh@.service" 2>/dev/null; then
    cp "$UNIT_SRC" "$UNIT_DIR/multica-daemon-dsh@.service"
  fi
  "$SYSTEMCTL_BIN" --user daemon-reload
  "$SYSTEMCTL_BIN" --user enable "$(unit_name "$gen")"
  "$SYSTEMCTL_BIN" --user start "$(unit_name "$gen")"

  # Wait for the successor's drain credential + a live health endpoint
  # before touching the predecessor.
  local drain_file="$gen_dir/daemon-drain.json" port="" deadline=$(( SECONDS + wait_seconds ))
  while (( SECONDS < deadline )); do
    port="$(json_field "$drain_file" port || true)"
    [[ -n "$port" ]] && break
    sleep 1
  done
  if [[ -z "$port" ]]; then
    remove_failed_gen "$gen"
    [[ "$from_main" == 1 ]] && restore_main_split "$gen"
    die "gen $gen published no drain credential within ${wait_seconds}s (see journalctl --user -u $(unit_name "$gen")); failed generation removed, predecessor left running"
  fi
  if ! wait_for_health "$port" "$wait_seconds"; then
    remove_failed_gen "$gen"
    [[ "$from_main" == 1 ]] && restore_main_split "$gen"
    die "gen $gen never reported status running on 127.0.0.1:$port within ${wait_seconds}s; failed generation removed, predecessor left running"
  fi
  log "gen $gen healthy (status running) on 127.0.0.1:$port"

  if [[ -n "$prev_gen" ]]; then
    retire_gen "$prev_gen" "$drain_seconds"
    # Reboot survival belt-and-braces: retire_gen already disabled the
    # predecessor as soon as its retire was accepted (a timed-out drain
    # dies inside retire_gen, before reaching here).
    disable_gen "$prev_gen"
    log "gen $prev_gen retired; gen $gen is now the dsh runtime"
  else
    log "no predecessor generation; gen $gen is now the dsh runtime"
  fi
}

cmd_status() {
  [[ -d "$ROOT/gens" ]] || { log "no generations under $ROOT"; return 0; }
  local d gen
  for d in "$ROOT"/gens/*/; do
    gen="$(basename "$d")"
    [[ "$gen" =~ ^[0-9]+$ ]] || continue
    local state="unknown"
    if [[ "$DRY_RUN" == 1 ]]; then state="dry-run";
    else state="$("$SYSTEMCTL_BIN" --user is-active "$(unit_name "$gen")" 2>/dev/null || true)"; fi
    local port instance did
    port="$(json_field "$d/daemon-drain.json" port || echo -)"; [[ -n "$port" ]] || port="-"
    instance="$(json_field "$d/daemon-drain.json" instance_id || echo -)"; [[ -n "$instance" ]] || instance="-"
    did="$(json_field "$d/daemon-drain.json" daemon_id || echo -)"; [[ -n "$did" ]] || did="-"
    printf 'gen %s\t%s\tport=%s\tdaemon_id=%s\tinstance_id=%s\n' "$gen" "$state" "$port" "$did" "$instance"
  done
}

main() {
  local cmd="${1:-}"
  case "$cmd" in
    rollout) shift; cmd_rollout "$@" ;;
    status) cmd_status ;;
    *) die "usage: dsh-runtime-ctl <rollout <gen> --binary <path> [--sha <sha>] [--from-main] [--dry-run] | status>" ;;
  esac
}

main "$@"
