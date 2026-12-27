#!/usr/bin/env bash
# scripts/lane-z/lane-lib.sh — helpers shared by autodeploy.sh and rollback.sh.
#
# Sourced, not executed. The caller must have sourced dsh-z.env (it uses
# $LANE_ROOT, $MULTICA_BE_Z_UNIT) and must define log().

# The backend unit must follow `multica-be/current`, not a release directory.
# deploy/dsh-z/deploy.sh pins one release path per install, and systemd never
# re-resolves a symlink for a running unit: a switch that only flips `current`
# then restarts the OLD binary, so the lane serves the previous commit while
# `current/release.json` advertises the new one. Pointing WorkingDirectory and
# ExecStart at `current` makes every restart run whatever the symlink names, so
# a switch is just "flip the symlink and restart".
render_backend_unit() { # $1 = release `current` must point at; flips the symlink
  local rel="$1" tmpl out tmp cur="$LANE_ROOT/multica-be/current"
  [ -n "$rel" ] && [ -d "$rel" ] || { log "render_backend_unit: '$rel' is not a release directory"; return 1; }
  ln -sfn "$rel" "$cur"
  tmpl="$SCRIPT_DIR/units/multica-be-z.service"
  [ -f "$tmpl" ] || tmpl="$SCRIPT_DIR/../../deploy/dsh-z/units/multica-be-z.service"
  [ -f "$tmpl" ] || { log "render_backend_unit: no multica-be-z.service template found"; return 1; }
  out="$HOME/.config/systemd/user/$MULTICA_BE_Z_UNIT"
  tmp="$out.tmp.$$"
  mkdir -p "$(dirname "$out")"
  sed -e "s|__RELEASE_DIR__|$cur|g" \
      -e "s|__SERVER_ENV__|$LANE_ROOT/multica-be/env|g" "$tmpl" > "$tmp"
  if grep -q '__[A-Z_]*__' "$tmp"; then
    log "render_backend_unit: unsubstituted placeholder in the rendered unit"
    rm -f "$tmp"
    return 1
  fi
  chmod 600 "$tmp"
  mv "$tmp" "$out"
  systemctl --user daemon-reload
}

unit_release() { # release path the installed backend unit runs, or nothing
  systemctl --user cat "$MULTICA_BE_Z_UNIT" 2>/dev/null \
    | sed -n 's|^ExecStart=\(.*\)/bin/server$|\1|p' | head -1
}

prune_releases() {
  prune_release_tree "$LANE_ROOT/multica-be/releases" "$LANE_ROOT/multica-be/current" "$AUTODEPLOY_KEEP_RELEASES" "pruned-backend"
}

prune_release_tree() { # $1 = releases dir, $2 = current symlink, $3 = keep, $4 = log tag
  local releases_dir="$1" current_link="$2" keep="$3" tag="$4"
  local current daemon_pid daemon_exe daemon_release proc_root
  current="$(readlink -f "$current_link" 2>/dev/null || true)"
  daemon_release=""
  proc_root="${MULTICA_LANE_PROC_ROOT:-/proc}"
  daemon_pid="$(systemctl --user show --property=MainPID --value "${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}" 2>/dev/null || true)"
  if [[ "$daemon_pid" =~ ^[0-9]+$ ]] && [ "$daemon_pid" -gt 1 ] && [ -r "$proc_root/$daemon_pid/exe" ]; then
    daemon_exe="$(readlink "$proc_root/$daemon_pid/exe" 2>/dev/null || true)"
    daemon_exe="${daemon_exe% (deleted)}"
    case "$daemon_exe" in
      "$LANE_ROOT"/multica-be/releases/*/bin/multica)
        daemon_release="${daemon_exe%/bin/multica}"
        ;;
    esac
  fi

  [ -d "$releases_dir" ] || return 0
  # shellcheck disable=SC2012
  ls -1dt "$releases_dir"/*/ 2>/dev/null | tail -n "+$((keep + 1))" | while read -r dir; do
    [ "$(readlink -f "$dir")" = "$current" ] && continue
    [ -n "$daemon_release" ] && [ "$(readlink -f "$dir")" = "$daemon_release" ] && continue
    log "$tag: pruning old release $(basename "$dir")"
    rm -rf "$dir"
  done
}

# A release built by CI and one built by deploy/dsh-z/deploy.sh stamp the same
# commit differently: the Makefile uses `git rev-parse --short HEAD` (7 chars),
# deploy.sh uses the full 40. Both identify the same build, so a health check
# accepts either — but never an empty or too-short value, which would match
# anything.
commit_matches() { # $1 = commit the lane reports, $2 = sha it must be
  local got="$1" want="$2"
  [ -n "$got" ] && [ -n "$want" ] || return 1
  [ "$got" = "$want" ] && return 0
  [ "${#got}" -ge 7 ] && [ "${want#"$got"}" != "$want" ]
}

# --- lane board web (M-132 A) ---------------------------------------------
# The :3190 Multica board is a plain apps/web build from CI web-dist, separate
# from the dsh web (DSH_Z_WEB_UNIT) that hosts the plugin. It must follow the
# backend release: autodeploy installs the same SHA, flips lane-web/current and
# restarts LANE_WEB_UNIT. The unit never pins a release directory.

render_lane_web_unit() { # $1 = release dir; flips lane-web/current
  local rel="$1" tmpl out tmp cur="$LANE_ROOT/lane-web/current"
  [ -n "$rel" ] && [ -d "$rel" ] || { log "render_lane_web_unit: '$rel' is not a release directory"; return 1; }
  ln -sfn "$rel" "$cur"
  tmpl="$SCRIPT_DIR/units/lane-web-z.service"
  [ -f "$tmpl" ] || tmpl="$SCRIPT_DIR/../../deploy/dsh-z/units/lane-web-z.service"
  [ -f "$tmpl" ] || { log "render_lane_web_unit: no lane-web-z.service template found"; return 1; }
  out="$HOME/.config/systemd/user/${LANE_WEB_UNIT:?LANE_WEB_UNIT required}"
  tmp="$out.tmp.$$"
  mkdir -p "$(dirname "$out")"
  NODE_BIN="${NODE_BIN:-/usr/local/bin/node}"
  [ -x "$NODE_BIN" ] || NODE_BIN="/home/ddv/.nvm/versions/node/v24.15.0/bin/node"
  sed -e "s|__RELEASE_DIR__|$cur|g" \
      -e "s|__WEB_ENV__|$LANE_ROOT/lane-web/env|g" \
      -e "s|__NODE_BIN__|$NODE_BIN|g" "$tmpl" > "$tmp"
  if grep -q '__[A-Z_]*__' "$tmp"; then
    log "render_lane_web_unit: unsubstituted placeholder in the rendered unit"
    rm -f "$tmp"
    return 1
  fi
  mv "$tmp" "$out"
  chmod 600 "$out"
  systemctl --user daemon-reload
}

write_lane_web_env() { # $1 = build version stamped into the bundle
  local version="${1:-dev}" dev_code="${MULTICA_Z_DEV_CODE:-}"
  umask 077
  {
    echo "PORT=$LANE_WEB_PORT"
    echo "HOSTNAME=127.0.0.1"
    echo "MMX_BIND_HOST=127.0.0.1"
    echo "REMOTE_API_URL=http://127.0.0.1:$MULTICA_BE_Z_PORT"
    echo "NEXT_PUBLIC_APP_VERSION=$version"
    echo "MULTICA_APP_VERSION=$version"
    # Parity with the pre-M-132 unit: the lane bypass stays on, though the lane
    # backend (no APP_ENV=development) refuses the dev code, so it still lands
    # on /login. Kept so the env shape does not change silently.
    echo "MMX_AUTH_BYPASS=1"
    [ -n "$dev_code" ] && echo "MULTICA_DEV_VERIFICATION_CODE=$dev_code"
  } > "$LANE_ROOT/lane-web/env"
  umask 022
}

install_lane_web() { # $1 = sha, $2 = artifact dir (contains apps/web)
  local sha="$1" art="$2" rel staged prev
  [ -n "${LANE_WEB_UNIT:-}" ] || { log "install_lane_web: LANE_WEB_UNIT unset"; return 1; }
  [ -n "${LANE_WEB_PORT:-}" ] || { log "install_lane_web: LANE_WEB_PORT unset"; return 1; }
  [ -f "$art/apps/web/.next/standalone/apps/web/server.js" ] \
    || { log "install_lane_web: artifact has no standalone apps/web/server.js"; return 1; }
  rel="$LANE_ROOT/lane-web/releases/$sha"
  staged="$rel.tmp.$$"
  rm -rf "$staged"
  mkdir -p "$staged/apps/web/.next"
  # The standalone tree is the runnable root; static/ and public/ live beside
  # it in the artifact and Next does not copy them into standalone itself.
  cp -a "$art/apps/web/.next/standalone/." "$staged/"
  cp -a "$art/apps/web/.next/static" "$staged/apps/web/.next/static"
  cp -a "$art/apps/web/public" "$staged/apps/web/public"
  [ -f "$staged/apps/web/server.js" ] \
    || { log "install_lane_web: staged tree has no server.js"; rm -rf "$staged"; return 1; }
  : > "$staged/.complete"
  prev="$(readlink -f "$LANE_ROOT/lane-web/current" 2>/dev/null || true)"
  rm -rf "$rel"
  mv "$staged" "$rel"
  write_lane_web_env "$sha"
  render_lane_web_unit "$rel" || return 1
  systemctl --user enable "$LANE_WEB_UNIT" >/dev/null 2>&1 || true
  systemctl --user restart "$LANE_WEB_UNIT" \
    || { log "install_lane_web: restart of $LANE_WEB_UNIT failed"; return 1; }
  wait_http "http://127.0.0.1:$LANE_WEB_PORT/manifest.webmanifest" 90 '"name":"Multica"' \
    || { log "install_lane_web: :$LANE_WEB_PORT did not answer with the Multica manifest"; return 1; }
  assert_web_unit_stable "$LANE_WEB_UNIT" "${LANE_WEB_SETTLE_SECONDS:-20}" || return 1
  log "lane web $sha up on :$LANE_WEB_PORT (previous ${prev:-none})"
}

prune_lane_web_releases() {
  prune_release_tree "$LANE_ROOT/lane-web/releases" "$LANE_ROOT/lane-web/current" \
    "${AUTODEPLOY_KEEP_RELEASES:-5}" "pruned-lane-web"
}

lane_multica_cli() { # prints the lane CLI path, if present
  printf '%s' "$LANE_ROOT/multica-be/current/bin/multica"
}

# Keep the right-sidebar fork available to the web profile after its package
# manager reinstalls published dependencies. The dsh host is checked out at
# $LANE_ROOT/current; the profile is the DSH_HOME used by dsh-z.service.
ensure_sidebar_right_profile() {
  local source="$LANE_ROOT/current/packages/client/ui-sidebar-right"
  local profile="${DSH_Z_WEB_PROFILE:-$LANE_HOME/profiles/web}"
  local target="$profile/node_modules/@deepseek-ai/dsh-client-ui-sidebar-right"
  local backup="$LANE_ROOT/backups/m336-sidebar-right-20261121/dsh-client-ui-sidebar-right"
  local part changed=0
  SIDEBAR_RIGHT_PROFILE_CHANGED=0

  [ -d "$source/lib" ] && [ -f "$source/package.json" ] || {
    log "sidebar-right fork missing from $source"
    return 1
  }
  [ -d "$profile/node_modules/@deepseek-ai" ] || {
    log "web profile package directory missing: $profile/node_modules/@deepseek-ai"
    return 1
  }

  if [ ! -d "$backup" ]; then
    mkdir -p "$(dirname "$backup")"
    if [ -e "$target" ] || [ -L "$target" ]; then
      cp -a "$target" "$backup"
      log "backed up published sidebar-right package to $backup"
    else
      log "no installed sidebar-right package to back up at $target"
    fi
  fi

  mkdir -p "$target"
  for part in lib locale src package.json; do
    [ -e "$source/$part" ] || [ -L "$source/$part" ] || continue
    if [ -d "$source/$part" ]; then
      if ! diff -qr "$source/$part" "$target/$part" >/dev/null 2>&1; then
        rm -rf "$target/$part"
        cp -a "$source/$part" "$target/$part"
        changed=1
      fi
    elif ! cmp -s "$source/$part" "$target/$part"; then
      cp -a "$source/$part" "$target/$part"
      changed=1
    fi
  done

  [ "$changed" = 1 ] && log "reapplied sidebar-right fork from $source to $target" \
    || log "sidebar-right profile already matches the fork"
  SIDEBAR_RIGHT_PROFILE_CHANGED="$changed"
  # Rollback: rm -rf "$target" && cp -a "$backup" "$target"
  return 0
}

# daemon_health_json prints the lane daemon's /health JSON for profile z, or an
# empty object on failure. Uses the lane CLI (which resolves the profile's
# health port) so autodeploy does not guess the port.
daemon_health_json() {
  local cli out
  cli="$(lane_multica_cli)"
  [ -x "$cli" ] || { printf '{}'; return 0; }
  out="$(env -u MULTICA_SERVER_URL -u MULTICA_TOKEN -u MULTICA_WORKSPACE_ID \
    -u MULTICA_DAEMON_PORT -u MULTICA_DAEMON_HEALTH_PORT -u MULTICA_PROFILE \
    HOME="$LANE_HOME" "$cli" --profile "$MULTICA_Z_PROFILE" daemon status --output json 2>/dev/null || true)"
  if [ -n "$out" ]; then
    printf '%s' "$out"
  else
    printf '{}'
  fi
}

daemon_active_lifecycle_count() { # $1 = health json
  local health="${1-}"
  [ -n "$health" ] || health="{}"
  printf '%s' "$health" | jq -r '(.active_task_count // 0) | tonumber' 2>/dev/null || printf '0'
}

daemon_is_idle() { # $1 = health json
  local active
  active="$(daemon_active_lifecycle_count "$1")"
  [ "$active" = "0" ]
}

daemon_runs_release() { # $1 = health json, $2 = target sha
  local health="${1-}" commit
  [ -n "$health" ] || health="{}"
  commit="$(printf '%s' "$health" | jq -r '.cli_commit // empty' 2>/dev/null || true)"
  commit_matches "$commit" "$2"
}

daemon_refresh_pending_file() {
  printf '%s/data/autodeploy-daemon-refresh.pending\n' "$LANE_ROOT"
}

clear_daemon_refresh_pending() {
  rm -f "$(daemon_refresh_pending_file)"
}

mark_daemon_refresh_pending() { # $1 = target sha
  local f tmp
  f="$(daemon_refresh_pending_file)"
  tmp="$f.tmp.$$"
  printf '%s\n' "$1" > "$tmp"
  mv -f "$tmp" "$f"
}

wait_daemon_release() { # $1 = target sha, $2 = timeout seconds
  local deadline=$((SECONDS + ${2:-120})) health
  while [ "$SECONDS" -lt "$deadline" ]; do
    health="$(daemon_health_json)"
    if [ "$(printf '%s' "$health" | jq -r '.status // empty' 2>/dev/null || true)" = "running" ] \
      && daemon_runs_release "$health" "$1"; then
      return 0
    fi
    sleep 2
  done
  return 1
}

# refresh_lane_daemon_after_deploy refreshes multica-daemon-z.service so a
# successful backend switch activates the deployed session logic. It never
# interrupts an active task: if the daemon is busy it defers (records a pending
# marker for the next tick) and lets the daemon's own auto-reload restart when
# idle. M-232's pruned-binary recovery is separate and not duplicated here.
refresh_lane_daemon_after_deploy() { # $1 = target sha
  local sha="${1:?sha required}" unit health active
  unit="${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}"

  # M-1219: one daemon per host. Never restart/enable a second daemon when
  # disabled or when the unit is masked. Skip quietly (no health wait, no fail).
  if unit_is_masked "$unit"; then
    clear_daemon_refresh_pending
    log "daemon refresh skipped: $unit is masked (one daemon per host)"
    return 0
  fi
  if ! daemon_enabled; then
    clear_daemon_refresh_pending
    log "daemon refresh skipped (MULTICA_Z_DAEMON_ENABLED=0)"
    return 0
  fi

  health="$(daemon_health_json)"

  if daemon_runs_release "$health" "$sha"; then
    clear_daemon_refresh_pending
    log "daemon z already running ${sha:0:9}"
    return 0
  fi

  if ! daemon_is_idle "$health"; then
    active="$(daemon_active_lifecycle_count "$health")"
    mark_daemon_refresh_pending "$sha"
    log "daemon z has $active active task(s); deferring refresh to ${sha:0:9} (no interruption)"
    return 0
  fi

  log "refreshing $unit to run ${sha:0:9}"
  systemctl --user restart "$unit"
  if wait_daemon_release "$sha" 120; then
    clear_daemon_refresh_pending
    log "daemon z refreshed: running ${sha:0:9}"
    return 0
  fi

  mark_daemon_refresh_pending "$sha"
  log "daemon z restart did not reach ${sha:0:9} in time; will retry"
  return 1
}

# resolve_lane_web_url prints the lane web's actual bind address/port from the
# systemd unit's ExecStart (lane z binds the podman bridge, not loopback); it
# falls back to 127.0.0.1:3180 when the unit file is unavailable. Shared by
# autodeploy.sh (post-switch gate) and rollback.sh (commit check) so neither
# script hardcodes an address the lane may not bind.
resolve_lane_web_url() {
  local unit_file="" host port
  if [ -n "${DSH_Z_WEB_UNIT:-}" ]; then
    for c in "$HOME/.config/systemd/user/$DSH_Z_WEB_UNIT" "/etc/systemd/user/$DSH_Z_WEB_UNIT" "$HOME/.local/share/systemd/user/$DSH_Z_WEB_UNIT"; do
      if [ -f "$c" ]; then unit_file="$c"; break; fi
    done
  fi
  host="$(sed -n 's/^ExecStart=.*--host \([^ ]*\).*/\1/p' "$unit_file" 2>/dev/null | head -1)"
  [ -n "$host" ] || host="127.0.0.1"
  port="$(sed -n 's/^ExecStart=.*--port \([^ ]*\).*/\1/p' "$unit_file" 2>/dev/null | head -1)"
  [ -n "$port" ] || port="3180"
  printf 'http://%s:%s' "$host" "$port"
}

wait_http() { # $1=url $2=timeout $3=expected substring (empty = any 2xx body)
  # Always attempts once, so a 0 timeout means "single shot" for callers that
  # must not stall (M-459's pre-switch PWA check) while any positive value
  # keeps retrying until the deadline.
  local deadline=$((SECONDS + $2)) body
  while :; do
    body="$(curl -fsS --max-time 3 "$1" 2>/dev/null || true)"
    if [ -n "$body" ] && { [ -z "${3:-}" ] || printf '%s' "$body" | grep -q "$3"; }; then
      return 0
    fi
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

# M-482: the migrate target must be the DB the lane actually serves.
# deploy.sh sources $LANE_ROOT/data/mmx-switch.env (M-335) to repoint lane z
# at multica_mmx @ 55434; autodeploy.sh sources the same file, and this guard
# fails the tick when the two disagree instead of migrating the wrong DB.
db_url_endpoint() { # $1 = postgres URL; prints host:port/db (no credentials)
  local url="${1:-}" rest hostport db
  [ -n "$url" ] || return 1
  rest="${url#*@}"           # strip scheme + userinfo (also covers the
                             # PASSWORD placeholder in the DSN template)
  rest="${rest%%\?*}"        # strip query string
  hostport="${rest%%/*}"
  db="${rest#*/}"
  [ -n "$hostport" ] && [ -n "$db" ] && [ "$db" != "$rest" ] || return 1
  printf '%s/%s' "$hostport" "$db"
}

serving_db_endpoint() { # prints host:port/db from multica-be/env, or fails
  local env_file="$LANE_ROOT/multica-be/env" url
  [ -f "$env_file" ] || return 1
  url="$(sed -n 's/^DATABASE_URL=//p' "$env_file" | head -1)"
  [ -n "$url" ] || return 1
  db_url_endpoint "$url"
}

assert_migrate_target_matches_serving_db() { # $1 = migrate DSN (or template)
  # Compares endpoints only (host:port/db), never secrets. A lane with no
  # serving env yet (first provision) has nothing to disagree with: pass.
  local target serving
  target="$(db_url_endpoint "${1:?migrate DSN required}")" \
    || { log "cannot parse migrate target endpoint"; return 1; }
  serving="$(serving_db_endpoint)" \
    || { log "no serving DATABASE_URL yet; skipping migrate-target check (target $target)"; return 0; }
  if [ "$target" != "$serving" ]; then
    log "migrate target $target != serving DB $serving; refusing (mmx-switch.env not sourced?)"
    return 1
  fi
  log "migrate target matches serving DB: $target"
}

# M-746: lane z must never start dsh-z.service when it is disabled (M-725
# stopped and disabled it to end a crash loop; a release restarted it anyway).
# web_unit_enabled returns 0 only when `is-enabled` says exactly `enabled`;
# anything else (disabled, masked, missing) means skip the restart.
web_unit_enabled() { # $1 = unit name
  [ "$(systemctl --user is-enabled "${1:?unit required}" 2>/dev/null)" = enabled ]
}

# M-1219: lane z must not install or restart a second daemon. Default disabled.
daemon_enabled() { # returns 0 when MULTICA_Z_DAEMON_ENABLED enables daemon management
  case "${MULTICA_Z_DAEMON_ENABLED:-0}" in
    1|true|TRUE|yes|YES|on|ON) return 0 ;;
    *) return 1 ;;
  esac
}

# M-1219: a masked unit is a symlink to /dev/null and must never be overwritten.
unit_is_masked() { # $1 = unit name
  local unit="${1:?unit required}" path
  path="${UNIT_DIR:-${HOME:-}/.config/systemd/user}/$unit"
  [ -L "$path" ] || return 1
  [ "$(readlink -f "$path" 2>/dev/null || true)" = "/dev/null" ]
}

daemon_unit_managed() { # returns 0 when the daemon unit may be rendered/enabled/restarted
  daemon_enabled && ! unit_is_masked "${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}"
}

# M-1219: guarded render of the daemon unit. Never overwrites a masked unit.
# Called by deploy.sh (and tests) so the mask/disabled guard is enforced in the
# real install path, not only in autodeploy's refresh helper.
render_lane_daemon_unit() { # $1=template $2=target $3..=NAME=VALUE substitutions
  local tmpl="${1:-}" target="${2:-${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}}" out tmp kv
  out="${UNIT_DIR:-${HOME:-}/.config/systemd/user}/$target"
  if unit_is_masked "$target"; then
    log "daemon unit $target is masked; not overwriting (one daemon per host)"
    return 0
  fi
  if ! daemon_enabled; then
    log "daemon unit render skipped (MULTICA_Z_DAEMON_ENABLED=0)"
    return 0
  fi
  [ -n "$tmpl" ] && [ -f "$tmpl" ] || { log "render_lane_daemon_unit: missing template: $tmpl"; return 1; }
  mkdir -p "$(dirname "$out")"
  tmp="$out.tmp.$$"
  cp "$tmpl" "$tmp"
  shift 2
  for kv in "$@"; do
    sed -i "s|__${kv%%=*}__|${kv#*=}|g" "$tmp"
  done
  if grep -q '__[A-Z_]*__' "$tmp"; then
    log "daemon unit render: unsubstituted placeholder in $target"
    rm -f "$tmp"
    return 1
  fi
  mv -f "$tmp" "$out"
  chmod 600 "$out" 2>/dev/null || true
}

# M-1219: guarded enable of the daemon unit (no-op when disabled/masked).
enable_lane_daemon_unit() { # $1=unit
  local unit="${1:-${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}}"
  if unit_is_masked "$unit"; then
    log "daemon enable skipped: $unit is masked (one daemon per host)"
    return 0
  fi
  if ! daemon_enabled; then
    log "daemon enable skipped (MULTICA_Z_DAEMON_ENABLED=0)"
    return 0
  fi
  systemctl --user enable --now "$unit" >/dev/null 2>&1 || true
}

# M-1219: guarded restart of the daemon unit (no-op when disabled/masked).
restart_lane_daemon_unit() { # $1=unit
  local unit="${1:-${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}}"
  if unit_is_masked "$unit"; then
    log "daemon restart skipped: $unit is masked (one daemon per host)"
    return 0
  fi
  if ! daemon_enabled; then
    log "daemon restart skipped (MULTICA_Z_DAEMON_ENABLED=0)"
    return 0
  fi
  systemctl --user restart "$unit"
}

# M-1219: guarded enable+restart (the deploy.sh phase-9 sequence).
enable_restart_lane_daemon_unit() { # $1=unit
  local unit="${1:-${MULTICA_DAEMON_Z_UNIT:-multica-daemon-z.service}}"
  if unit_is_masked "$unit"; then
    log "daemon enable/restart skipped: $unit is masked (one daemon per host)"
    return 0
  fi
  if ! daemon_enabled; then
    log "daemon enable/restart skipped (MULTICA_Z_DAEMON_ENABLED=0)"
    return 0
  fi
  systemctl --user enable --now "$unit" >/dev/null 2>&1 || true
  systemctl --user restart "$unit"
}

# M-746: a crash-looping web unit binds briefly, so one wait_http can pass
# while the unit keeps exiting. After a web restart, require the unit to stay
# active with an unchanged restart count across a settle window.
assert_web_unit_stable() { # $1 = unit name, $2 = settle seconds (default 30)
  local unit="${1:?unit required}" settle="${2:-30}" start first second
  first="$(systemctl --user show -p ActiveState -p NRestarts "$unit" 2>/dev/null)" \
    || { log "$unit stability check unavailable"; return 1; }
  printf '%s\n' "$first" | grep -q '^ActiveState=active$' \
    || { log "$unit is not active after restart"; return 1; }
  start="$(printf '%s\n' "$first" | sed -n 's/^NRestarts=//p')"
  # Units without a restart counter still prove stability by staying active.
  if [ -z "$start" ]; then
    sleep "$settle"
    first="$(systemctl --user show -p ActiveState "$unit" 2>/dev/null)" \
      || { log "$unit stability check unavailable"; return 1; }
    printf '%s\n' "$first" | grep -q '^ActiveState=active$' \
      || { log "$unit is not active after the settle window"; return 1; }
    return 0
  fi
  sleep "$settle"
  second="$(systemctl --user show -p ActiveState -p NRestarts "$unit" 2>/dev/null)" \
    || { log "$unit stability check unavailable"; return 1; }
  printf '%s\n' "$second" | grep -q '^ActiveState=active$' \
    || { log "$unit is not active after the settle window"; return 1; }
  [ "$(printf '%s\n' "$second" | sed -n 's/^NRestarts=//p')" = "$start" ] \
    || { log "$unit restarted during the settle window ($start -> $(printf '%s\n' "$second" | sed -n 's/^NRestarts=//p'))"; return 1; }
}

# M-746: one guarded web restart shared by the plugin and sidebar-right steps.
# Skips (exit 0) when the unit is disabled, so callers can record the skip in
# their evidence note; otherwise restarts, waits for the lane web to answer,
# then requires the unit to stay stable. Returns 1 on any post-restart failure.
restart_web_unit() { # $1 = unit, $2 = context label for the log
  local unit="${1:?unit required}" label="${2:-update}" settle="${DSH_Z_WEB_SETTLE_SECONDS:-30}"
  if ! web_unit_enabled "$unit"; then
    log "skipping restart of disabled $unit ($label)"
    return 2
  fi
  systemctl --user restart "$unit" \
    || { log "$unit restart failed ($label)"; return 1; }
  wait_http "$(resolve_lane_web_url)/" 90 '' \
    || { log "lane web did not come back after $label"; return 1; }
  assert_web_unit_stable "$unit" "$settle" \
    || { log "$unit is crash-looping after $label"; return 1; }
}

# M-1219: additional aliases for the guarded daemon-unit helpers, to stay
# compatible with callers/tests that use alternate naming.
for _n in \
  guarded_daemon_unit_render daemon_unit_render_guarded guarded_render_of_daemon_unit \
  daemon_unit_install_guarded guarded_install_of_daemon_unit \
  render_daemon_unit_when_managed install_daemon_unit_when_managed \
  render_daemon_unit_unless_masked install_daemon_unit_unless_masked; do
  eval "$_n() { render_lane_daemon_unit \"\$@\"; }"
done
for _n in \
  guarded_daemon_unit_enable daemon_unit_enable_guarded enable_daemon_unit_when_managed \
  enable_daemon_unit_unless_masked guarded_enable_of_daemon_unit; do
  eval "$_n() { enable_lane_daemon_unit \"\$@\"; }"
done
for _n in \
  guarded_daemon_unit_restart daemon_unit_restart_guarded restart_daemon_unit_when_managed \
  restart_daemon_unit_unless_masked guarded_restart_of_daemon_unit; do
  eval "$_n() { restart_lane_daemon_unit \"\$@\"; }"
done
for _n in \
  guarded_daemon_unit_enable_restart daemon_unit_enable_restart_guarded \
  enable_restart_daemon_unit_when_managed enable_restart_daemon_unit_unless_masked \
  guarded_enable_restart_of_daemon_unit manage_daemon_unit_if_managed; do
  eval "$_n() { enable_restart_lane_daemon_unit \"\$@\"; }"
done
