#!/usr/bin/env bash
# scripts/lane-z/autodeploy.sh — pull-based CD for lane z (M-151, M-556).
#
# The host pulls; CI never reaches the lane. dsh-z-autodeploy.timer runs this
# every 60 s as `ddv`. It asks GitHub for the SHA the `production` tag points
# at (moved by deploy-main.yml only after production is green on that SHA),
# and — only when it differs from the release lane z is actually running
# (`multica-be/current/release.json`) — downloads that SHA's CI artifacts,
# backs the database up, installs the release, migrates, switches,
# health-checks, and comments the evidence on the merged PR's card.
#
# M-556 (unified release): the lane follows the production pin, never the
# branch head. A SHA production does not have is never installed, so the two
# sides cannot drift. A lane z failure is reported and retried; it never rolls
# back production.
#
# No rebuild: every artifact comes from CI. A missing or mismatched artifact is
# a red report, never a local build.
#
# Invariants this script holds:
#   * one deploy at a time (flock); a tick that loses the lock exits 0 quietly
#   * pinned SHA wins: the production pin is re-read after download, so a
#     superseded SHA is dropped instead of deployed
#   * a SHA that already failed is not retried every minute (data/autodeploy.failed)
#   * rollback switches binaries only — it NEVER restores the database. A
#     pg_restore over a live DB silently loses every write since the dump; the
#     dump path goes in the red report for a human to decide.
#   * the plugin bundle (and therefore dsh-z.service) is only touched when the
#     bundle content actually changed
#
# Usage:
#   autodeploy.sh                one tick (this is what the timer runs)
#   autodeploy.sh --dry-run      print what a tick would do; changes nothing
#   autodeploy.sh --sha <sha>    deploy a specific commit (still needs a green
#                                push run and its artifacts)
#   autodeploy.sh --drill-fail-health
#                                rollback drill: run a real deploy and force the
#                                post-switch health assertion to fail, so the
#                                rollback path and the red report are exercised.
#                                Posts nothing; prints the report it would send.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# The timer runs the installed copy under AUTODEPLOY_BIN_DIR, where
# install-units.sh also drops dsh-z.env; a repo checkout keeps the same file two
# levels up. Sourcing the copy means the host never depends on a task checkout
# that disappears.
ENV_FILE="$SCRIPT_DIR/dsh-z.env"
[ -f "$ENV_FILE" ] || ENV_FILE="$SCRIPT_DIR/../../deploy/dsh-z/dsh-z.env"
# shellcheck source=/dev/null
. "$ENV_FILE"
# Persistent switch override (M-335/M-482): deploy/dsh-z/deploy.sh sources
# $LANE_ROOT/data/mmx-switch.env to repoint lane z at multica_mmx @ 55434.
# autodeploy.sh must use the same environment, or it backs up and migrates
# multica_z @ 5432 while the lane serves multica_mmx — the M-469 rollback.
if [ -f "$LANE_ROOT/data/mmx-switch.env" ]; then
  # shellcheck source=/dev/null
  . "$LANE_ROOT/data/mmx-switch.env"
fi
# shellcheck source=./lane-lib.sh
. "$SCRIPT_DIR/lane-lib.sh"

log() { printf '[autodeploy %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }

# Every failure goes through fail(): it records why and returns non-zero so the
# ERR trap runs the rollback and the red report. A bare `exit 1` skips the trap
# and leaves a half-switched lane with nobody told.
fail() { # $1 = reason
  FAIL_REASON="$1"
  log "FAILED: $1"
  return 1
}

DRY_RUN=0
DRILL_FAIL_HEALTH=0
FORCE_SHA=""
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --drill-fail-health) DRILL_FAIL_HEALTH=1 ;;
    --sha) shift; FORCE_SHA="${1:-}" ;;
    -h|--help) sed -n '2,40p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) printf 'unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
  shift
done

mkdir -p "$AUTODEPLOY_LOG_DIR" "$AUTODEPLOY_BACKUP_DIR" "$LANE_ROOT/artifacts" "$LANE_ROOT/data"
LOG_FILE="$AUTODEPLOY_LOG_DIR/$(date -u +%Y%m%dT%H%M%SZ).log"
# Everything this run says also lands in its own log file, so the evidence
# comment can point at one path instead of pasting journal output.
exec > >(tee -a "$LOG_FILE") 2>&1

SHA=""
RUN_ID=""
LANE_COMMIT=""
REPORT_FAILED=0
SWITCHED=0
FAILED=0
FAIL_REASON=""
PREV_REL=""

on_error() { # $1 = line
  local rc=$?
  trap - ERR
  set +e
  FAILED=1
  FAIL_REASON="${FAIL_REASON:-command failed (rc=$rc) at line $1}"
  log "FAILED in step '$STEP': $FAIL_REASON"
  if [ -n "$SHA" ] && [ "$DRY_RUN" = 0 ]; then
    local failed_marker="$LANE_ROOT/data/autodeploy.failed"
    printf '%s\n' "$SHA" > "$failed_marker.tmp.$$"
    mv -f "$failed_marker.tmp.$$" "$failed_marker"
    log "recorded failed target $SHA in $failed_marker"
  fi
  if [ "$SWITCHED" = 1 ]; then
    log "rolling back to the previous release"
    bash "$SCRIPT_DIR/rollback.sh" || log "ROLLBACK FAILED — lane z may be on the broken release"
  else
    rm -rf "$LANE_ROOT/multica-be/releases/$SHA.tmp.$$"
    log "nothing was switched; lane z still runs ${PREV_REL:-the previous release}"
  fi
  # report() prints instead of posting during a drill, so the red body is
  # always visible — the drill exists to prove exactly that text.
  report red
  log "log: $LOG_FILE"
  exit 1
}
trap 'on_error $LINENO' ERR

# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

free_gb() { df -BG --output=avail /mnt/workspace | tail -1 | tr -dc '0-9'; }

# Every stage announces itself and clears the failure reason, so a red report
# names the step that actually broke instead of a stale one.
step() {
  STEP="$1"
  FAIL_REASON=""
  log "step: $1"
}

release_sha() { # sha of the release lane z currently runs
  local f="$LANE_ROOT/multica-be/current/release.json"
  [ -f "$f" ] || { printf 'none'; return; }
  jq -r '.sha // "none"' "$f"
}

release_version() {
  jq -r '.version // "unknown"' "$LANE_ROOT/multica-be/current/release.json" 2>/dev/null || printf 'unknown'
}

release_pin_sha() { # SHA the production tag points at, or empty
  # M-556: deploy-main.yml moves this tag only after production is green on
  # the SHA, so the lane follows one release both sides share. Empty when the
  # tag is missing or unreachable — the tick skips instead of deploying head.
  # Parsed with jq (not gh --jq) so the shape is identical everywhere gh
  # answers, including the safety-test mock.
  gh api "repos/$AUTODEPLOY_REPO/git/ref/tags/${AUTODEPLOY_PIN_REF:-production}" 2>/dev/null \
    | jq -r '.object.sha // empty' 2>/dev/null || printf ''
}

run_for_sha() { # $1 = sha; run id of the successful push run for that sha
  gh run list --repo "$AUTODEPLOY_REPO" --workflow "$AUTODEPLOY_WORKFLOW" \
    --branch "$AUTODEPLOY_BRANCH" --event push --status success --limit 50 \
    --json headSha,databaseId \
    | jq -r --arg sha "$1" '[.[] | select(.headSha == $sha)][0].databaseId // empty'
}

promote_staged() { # $1 = live release dir, $2 = staged dir ($1.tmp.$$)
  # Replace $1 with $2 without ever merging into an existing directory.
  # Plain `mv $2 $1` moves $2 INSIDE $1 when $1 exists — a same-SHA retry,
  # a stale/broken release, or a rollback-then-redeploy would then serve
  # old contents under a fresh marker. Instead the existing $1 (if any) is
  # moved aside first; a failed promotion restores it, so the live tree is
  # either the complete staged tree or byte-identical to before.
  # Callers must guarantee $1 is not the CURRENT release dir of a running
  # unit (the switch step only promotes the non-running target SHA).
  local dst="$1" src="$2" aside
  [ -n "$dst" ] && [ -n "$src" ] && [ -d "$src" ] || { log "promote_staged: bad args '$dst' '$src'"; return 1; }
  aside="$dst.aside.$$"
  rm -rf "$aside"
  if [ -d "$dst" ]; then
    mv "$dst" "$aside" || { log "promote_staged: cannot move aside $dst"; return 1; }
  fi
  if mv "$src" "$dst"; then
    rm -rf "$aside"
    return 0
  fi
  log "promote_staged: promotion of $src to $dst failed; restoring"
  rm -rf "$dst"
  if [ -d "$aside" ]; then
    mv "$aside" "$dst" || { log "promote_staged: RESTORE FAILED for $dst (aside at $aside)"; return 1; }
  fi
  return 1
}
assert_health() { # $1 = sha the lane must report
  local sha="$1" commit web
  if [ "$DRILL_FAIL_HEALTH" = 1 ]; then
    log "drill: forcing the post-switch health assertion to fail"
    return 1
  fi
  wait_http "http://127.0.0.1:$MULTICA_BE_Z_PORT/healthz" 120 '"status":"ok"' \
    || { log "multica-be z /healthz did not answer ok"; return 1; }
  # M-746: when the web unit is disabled the web stays down by operator
  # choice (M-725); the backend is still verified above, but web probes
  # cannot pass and must not fail the release.
  # M-1381: when the serving dsh-z lives in a remote Incus container, backend
  # health checks server-00 only. A server-01 outage must never roll back the
  # server-00 backend; the plugin step verifies the remote container + served
  # SHA and retries via autodeploy-plugin.pending without rollback.
  if remote_dsh_z_enabled; then
    log "remote serving container enabled; backend /healthz ok (served UI verified in plugin step)"
    return 0
  fi
  if [ -n "${DSH_Z_WEB_UNIT:-}" ] && ! web_unit_enabled "$DSH_Z_WEB_UNIT"; then
    log "lane web unit $DSH_Z_WEB_UNIT is disabled; skipping web health probes"
    return 0
  fi
  # The lane web binds LANE_WEB_HOST (10.88.0.1, podman bridge), not loopback.
  web="$(resolve_lane_web_url)"
  wait_http "$web/multica/healthz" 60 '' \
    || { log "lane web /multica/healthz did not answer"; return 1; }
  # No /moct/status probe: the moct status route is only served under the
  # authenticated /multica/api/workspaces/<id>/moct/status, so a bare
  # /moct/status 404s on every deploy and failed a healthy lane (M-458).
  # /healthz + /multica/healthz prove the backend and web are up, and the
  # /multica/health commit match below proves the release that is up.
  commit="$(curl -fsS --max-time 5 "$web/multica/health" | jq -r '.commit // empty')" \
    || { log "lane web /multica/health did not answer"; return 1; }
  commit_matches "$commit" "$sha" \
    || { log "/multica/health reports commit '$commit', expected '$sha'"; return 1; }
  # CI-built releases answer with the short sha; the report quotes what the lane
  # actually said, not what we expected it to say.
  LANE_COMMIT="$commit"
  log "health ok: /multica/health commit=$commit"
}

bundle_hash() { # content hash of a plugin bundle, node_modules included
  [ -d "$1" ] || { printf 'missing'; return; }
  [ -n "$(find "$1" -type f -print -quit)" ] || { printf 'empty'; return; }
  ( cd "$1" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1 )
}

# --- M-1381: remote serving container helpers ------------------------------
# Since M-1220, dsh-z.service runs inside an Incus container on server-01 while
# autodeploy runs on server-00. Copy the already-built CI artifact tarball over
# SSH (never build on server-01 per M-1231), restart the container's user unit,
# and assert that the live served client.js contains the expected SHA prefix.
remote_dsh_z_enabled() {
  [ -n "${DSH_Z_REMOTE_HOST:-}" ] && [ -n "${DSH_Z_REMOTE_CONTAINER:-}" ]
}

remote_dsh_z_exec() { # $1 = remote bash command executed inside the container
  local cmd="$1"
  ssh -o BatchMode=yes -o ConnectTimeout=10 "$DSH_Z_REMOTE_HOST" \
    "incus exec $DSH_Z_REMOTE_CONTAINER -- bash -c $(printf '%q' "$cmd")"
}

remote_dsh_z_user_systemctl() { # systemctl --user <args...> as DSH_Z_REMOTE_USER
  local user="${DSH_Z_REMOTE_USER:-ddv}" args="" a
  for a in "$@"; do
    args+=" $(printf '%q' "$a")"
  done
  remote_dsh_z_exec "su - $(printf '%q' "$user") -c $(printf '%q' "XDG_RUNTIME_DIR=/run/user/\$(id -u) systemctl --user$args")"
}

remote_bundle_hash() { # $1 = bundle dir inside the serving container
  local dir="$1"
  remote_dsh_z_exec "d=$(printf '%q' "$dir"); [ -d \"\$d\" ] || { printf missing; exit 0; }; [ -n \"\$(find \"\$d\" -type f -print -quit)\" ] || { printf empty; exit 0; }; ( cd \"\$d\" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum | sha256sum | cut -d' ' -f1 )"
}

sync_plugin_bundle_remote() { # $1 = local artifact dir, $2 = container target dir
  local src="$1" dst="$2" user="${DSH_Z_REMOTE_USER:-ddv}"
  local qdst quser
  qdst="$(printf '%q' "$dst")"
  quser="$(printf '%q' "$user")"
  [ -f "$src/lib/client.js" ] || { log "artifact missing $src/lib/client.js"; return 1; }
  tar -C "$src" -cf - . \
    | ssh -o BatchMode=yes -o ConnectTimeout=10 "$DSH_Z_REMOTE_HOST" \
        "incus exec $DSH_Z_REMOTE_CONTAINER -- bash -c $(printf '%q' "set -euo pipefail
dst=$qdst
user=$quser
tmp=\"\$dst.tmp.\$\$\"
aside=\"\$dst.aside.\$\$\"
cleanup() { rm -rf \"\$tmp\"; }
trap cleanup EXIT
mkdir -p \"\$(dirname \"\$dst\")\" \"\$tmp\"
tar -xf - -C \"\$tmp\"
[ -f \"\$tmp/lib/client.js\" ] || { echo 'staged bundle missing lib/client.js' >&2; exit 1; }
chown -R \"\$user:\$user\" \"\$tmp\"
rm -rf \"\$aside\"
if [ -d \"\$dst\" ]; then mv \"\$dst\" \"\$aside\"; fi
if ! mv \"\$tmp\" \"\$dst\"; then
  rm -rf \"\$dst\"
  [ -d \"\$aside\" ] && mv \"\$aside\" \"\$dst\"
  exit 1
fi
rm -rf \"\$aside\"
")"
}

wait_http_host() { # $1=url $2=timeout $3=expected substring $4=optional Host header
  local url="$1" timeout="${2:-60}" expect="${3:-}" host="${4:-}"
  local deadline=$((SECONDS + timeout)) body
  local -a hdr=()
  [ -n "$host" ] && hdr=(-H "Host: $host")
  while :; do
    body="$(curl -fsS --max-time 5 "${hdr[@]}" "$url" 2>/dev/null || true)"
    if [ -n "$body" ] && { [ -z "$expect" ] || grep -q "$expect" <<<"$body"; }; then
      return 0
    fi
    [ "$SECONDS" -lt "$deadline" ] || return 1
    sleep 2
  done
}

assert_served_plugin_sha() { # $1 = expected full or >=9-char sha, $2 = timeout seconds
  local want="${1:?expected sha required}" timeout="${2:-45}"
  local short="${want:0:9}" base="${DSH_Z_SERVED_URL:-$(resolve_lane_web_url)}"
  local host="${DSH_Z_SERVED_HOST_HEADER:-}"
  local -a hdr=()
  local deadline=$((SECONDS + timeout)) html rel_url js
  [ -n "$host" ] && hdr=(-H "Host: $host")
  while :; do
    html="$(curl -fsS --max-time 10 "${hdr[@]}" "$base/" 2>/dev/null || true)"
    rel_url="$(grep -m1 -oE 'plugins/\?\?@multica/dsh-plugin/client\.js(&amp;|&)rev=[0-9a-f]+' <<<"$html" \
      | sed 's/&amp;/\&/g' || true)"
    if [ -n "$rel_url" ]; then
      js="$(curl -fsS --max-time 20 "${hdr[@]}" "$base/$rel_url" 2>/dev/null || true)"
      if [ -n "$js" ] && grep -qF "$short" <<<"$js"; then
        log "served plugin verified: $base/$rel_url contains $short"
        return 0
      fi
    fi
    if [ "$SECONDS" -ge "$deadline" ]; then
      if [ -z "$rel_url" ]; then
        log "served plugin check failed: no @multica/dsh-plugin/client.js URL found at $base/"
      else
        log "served plugin check failed: $base/$rel_url does not contain $short"
      fi
      return 1
    fi
    sleep 3
  done
}

restart_remote_web_unit() { # $1 = unit, $2 = label
  local unit="${1:?unit required}" label="${2:-update}" state
  if [ "$(remote_dsh_z_user_systemctl is-enabled "$unit" 2>/dev/null || true)" != "enabled" ]; then
    log "remote $unit in $DSH_Z_REMOTE_CONTAINER is not enabled; cannot serve updated bundle"
    return 1
  fi
  remote_dsh_z_user_systemctl restart "$unit" \
    || { log "remote $unit restart failed ($label)"; return 1; }
  sleep 2
  state="$(remote_dsh_z_user_systemctl show -p ActiveState --value "$unit" 2>/dev/null || true)"
  [ "$state" = "active" ] \
    || { log "remote $unit is not active after $label (state=${state:-unknown})"; return 1; }
}

# --- dsh-plugin sync state (M-1014) ----------------------------------------
# A deploy is not finished until the dsh-z plugin bundle carried by this
# release has been installed. The marker records which SHA still owes a
# plugin step so a later tick retries it even when release_sha already equals
# the production pin (the M-1014 drift: lane-web failed, release_sha was
# already the pin, and every later tick no-opped with the plugin stale).
plugin_pending_file() {
  printf '%s/data/autodeploy-plugin.pending\n' "$LANE_ROOT"
}

mark_plugin_pending() { # $1 = target sha
  local f tmp
  f="$(plugin_pending_file)"
  tmp="$f.tmp.$$"
  printf '%s\n' "$1" > "$tmp"
  mv -f "$tmp" "$f"
}

clear_plugin_pending() {
  rm -f "$(plugin_pending_file)"
}

# find_plugin_artifact_ancestor prints "<sha> <run-id>" for the newest ancestor
# of the target SHA whose successful push run still carries a dsh-plugin
# artifact. A production pin can land on a backend-only commit (its CI run
# skipped the frontend job), so the bundle must come from the newest release
# that built one instead of being left stale.
find_plugin_artifact_ancestor() { # $1 = target sha
  local target="$1" sha rid status
  gh run list --repo "$AUTODEPLOY_REPO" --workflow "$AUTODEPLOY_WORKFLOW" \
    --branch "$AUTODEPLOY_BRANCH" --event push --status success --limit 50 \
    --json headSha,databaseId \
    | jq -r --arg target "$target" '.[] | select(.headSha != $target) | "\(.headSha) \(.databaseId)"' \
    | while read -r sha rid; do
        [ -n "$sha" ] || continue
        status="$(gh api "repos/$AUTODEPLOY_REPO/compare/$sha...$target" 2>/dev/null | jq -r '.status // empty' 2>/dev/null || true)"
        case "$status" in
          ahead|identical) ;;
          *) continue ;;
        esac
        if gh api "repos/$AUTODEPLOY_REPO/actions/runs/$rid/artifacts" --jq \
             '.artifacts[] | select(.name == "dsh-plugin-'"$sha"'") | .name' 2>/dev/null | grep -q .; then
          printf '%s %s\n' "$sha" "$rid"
          break
        fi
      done
}

# download_plugin_artifact fetches the dsh-plugin bundle for the target SHA,
# falling back to the newest ancestor with one. Sets PLUGIN_PRESENT and
# PLUGIN_SOURCE_SHA. A missing artifact everywhere is not an error (the
# installed bundle is kept); a download failure for an artifact that exists is
# an error so the caller keeps the pending marker and retries next tick.
download_plugin_artifact() { # $1 = target sha, $2 = run id
  local sha="$1" rid="$2" art="$ART/dsh-plugin" anc anc_sha anc_rid
  PLUGIN_PRESENT=0
  PLUGIN_SOURCE_SHA="$sha"
  rm -rf "$art"
  if gh run download "$rid" --repo "$AUTODEPLOY_REPO" -n "dsh-plugin-$sha" -D "$art" 2>/dev/null; then
    PLUGIN_PRESENT=1
    return 0
  fi
  # Confirm the artifact is genuinely absent from this run before falling
  # back to an ancestor; a present-but-undownloadable artifact is a hard
  # failure so the caller keeps the pending marker and retries next tick.
  if gh api "repos/$AUTODEPLOY_REPO/actions/runs/$rid/artifacts" --jq \
       '.artifacts[] | select(.name == "dsh-plugin-'"$sha"'") | .name' 2>/dev/null | grep -q .; then
    log "dsh-plugin-$sha present in run $rid but download failed"
    return 1
  fi
  anc="$(find_plugin_artifact_ancestor "$sha" || true)"
  if [ -z "$anc" ]; then
    log "no dsh-plugin-$sha artifact in run $rid and none in an ancestor; keeping the installed bundle"
    return 0
  fi
  anc_sha="${anc%% *}"
  anc_rid="${anc##* }"
  log "no dsh-plugin-$sha artifact in run $rid; using ancestor $anc_sha (run $anc_rid)"
  if gh run download "$anc_rid" --repo "$AUTODEPLOY_REPO" -n "dsh-plugin-$anc_sha" -D "$art" 2>/dev/null; then
    PLUGIN_PRESENT=1
    PLUGIN_SOURCE_SHA="$anc_sha"
    return 0
  fi
  log "download of dsh-plugin-$anc_sha (run $anc_rid) failed"
  return 1
}

# apply_plugin_bundle installs the downloaded bundle (when present) and
# restarts dsh-z only when its content changed. Returns non-zero on failure so
# the caller keeps the pending marker and retries on a later tick.
apply_plugin_bundle() { # $1 = target sha the health check must report
  local sha="$1" new_hash old_hash expect_sha
  expect_sha="${PLUGIN_SOURCE_SHA:-$sha}"
  if [ "$PLUGIN_PRESENT" = 1 ]; then
    new_hash="$(bundle_hash "$ART/dsh-plugin")"
    if remote_dsh_z_enabled; then
      old_hash="$(remote_bundle_hash "$DSH_Z_PLUGIN_BUNDLE" 2>/dev/null || printf 'error')"
      if [ "$old_hash" = "error" ]; then
        printf 'failed (could not inspect bundle in %s:%s)\n' "$DSH_Z_REMOTE_HOST" "$DSH_Z_REMOTE_CONTAINER" > "$LANE_ROOT/data/autodeploy-plugin.note"
        log "could not inspect plugin bundle in $DSH_Z_REMOTE_HOST/$DSH_Z_REMOTE_CONTAINER"
        return 1
      fi
      if [ "$new_hash" = "$old_hash" ]; then
        if assert_served_plugin_sha "$expect_sha" 15; then
          printf 'unchanged (container bundle matches artifact, served %s verified)\n' "${expect_sha:0:9}" > "$LANE_ROOT/data/autodeploy-plugin.note"
          log "plugin bundle unchanged in $DSH_Z_REMOTE_CONTAINER; served ${expect_sha:0:9} verified"
          return 0
        fi
        log "container bundle hash matches artifact but served plugin != ${expect_sha:0:9}; restarting $DSH_Z_WEB_UNIT in $DSH_Z_REMOTE_CONTAINER"
        restart_remote_web_unit "$DSH_Z_WEB_UNIT" "served-sha repair" || {
          printf 'failed (restart skipped or failed in %s)\n' "$DSH_Z_REMOTE_CONTAINER" > "$LANE_ROOT/data/autodeploy-plugin.note"
          return 1
        }
        assert_served_plugin_sha "$expect_sha" 45 || {
          printf 'failed (served bundle does not match %s)\n' "${expect_sha:0:9}" > "$LANE_ROOT/data/autodeploy-plugin.note"
          return 1
        }
        printf 'updated from %s (container %s restarted, served %s verified)\n' "$expect_sha" "$DSH_Z_REMOTE_CONTAINER" "${expect_sha:0:9}" > "$LANE_ROOT/data/autodeploy-plugin.note"
        return 0
      fi
      log "plugin bundle changed ($old_hash -> $new_hash); copying CI artifact to $DSH_Z_REMOTE_HOST/$DSH_Z_REMOTE_CONTAINER and restarting $DSH_Z_WEB_UNIT"
      sync_plugin_bundle_remote "$ART/dsh-plugin" "$DSH_Z_PLUGIN_BUNDLE" || {
        printf 'failed (copy to %s:%s failed)\n' "$DSH_Z_REMOTE_HOST" "$DSH_Z_REMOTE_CONTAINER" > "$LANE_ROOT/data/autodeploy-plugin.note"
        log "could not copy the plugin bundle into $DSH_Z_REMOTE_HOST/$DSH_Z_REMOTE_CONTAINER:$DSH_Z_PLUGIN_BUNDLE"
        return 1
      }
      restart_remote_web_unit "$DSH_Z_WEB_UNIT" "plugin update" || {
        printf 'failed (restart of %s in %s failed)\n' "$DSH_Z_WEB_UNIT" "$DSH_Z_REMOTE_CONTAINER" > "$LANE_ROOT/data/autodeploy-plugin.note"
        return 1
      }
      assert_served_plugin_sha "$expect_sha" 45 || {
        printf 'failed (served bundle does not match %s after restart)\n' "${expect_sha:0:9}" > "$LANE_ROOT/data/autodeploy-plugin.note"
        return 1
      }
      printf 'updated from %s (container %s restarted, served %s verified)\n' "$expect_sha" "$DSH_Z_REMOTE_CONTAINER" "${expect_sha:0:9}" > "$LANE_ROOT/data/autodeploy-plugin.note"
      return 0
    fi
    old_hash="$(bundle_hash "$DSH_Z_PLUGIN_BUNDLE")"
    if [ "$new_hash" = "$old_hash" ]; then
      printf 'unchanged (artifact matches the installed bundle)\n' > "$LANE_ROOT/data/autodeploy-plugin.note"
      log "plugin bundle unchanged; $DSH_Z_WEB_UNIT not restarted"
    elif ! web_unit_enabled "$DSH_Z_WEB_UNIT"; then
      log "plugin bundle changed ($old_hash -> $new_hash); installing, skipping restart of disabled $DSH_Z_WEB_UNIT"
      mkdir -p "$DSH_Z_PLUGIN_BUNDLE"
      rsync -a --delete "$ART/dsh-plugin/" "$DSH_Z_PLUGIN_BUNDLE/" || { log "could not install the plugin bundle into $DSH_Z_PLUGIN_BUNDLE"; return 1; }
      printf 'updated (dsh-z restart skipped: unit disabled)\n' > "$LANE_ROOT/data/autodeploy-plugin.note"
    else
      log "plugin bundle changed ($old_hash -> $new_hash); installing and restarting $DSH_Z_WEB_UNIT"
      mkdir -p "$DSH_Z_PLUGIN_BUNDLE"
      rsync -a --delete "$ART/dsh-plugin/" "$DSH_Z_PLUGIN_BUNDLE/" || { log "could not install the plugin bundle into $DSH_Z_PLUGIN_BUNDLE"; return 1; }
      printf 'updated from %s (dsh-z restarted)\n' "$expect_sha" > "$LANE_ROOT/data/autodeploy-plugin.note"
      restart_web_unit "$DSH_Z_WEB_UNIT" "plugin update" || { log "lane web did not stabilize after the plugin update"; return 1; }
      assert_health "$sha" || { log "health check failed after the plugin update"; return 1; }
    fi
  else
    printf 'unchanged (no dsh-plugin artifact in this run)\n' > "$LANE_ROOT/data/autodeploy-plugin.note"
    log "no dsh-plugin artifact for $sha; keeping the installed bundle"
  fi
  return 0
}

resolve_card() { # $1 = sha; prints the issue identifier of the merged PR's card
  local sha="$1" pr ident
  pr="$(gh api "repos/$AUTODEPLOY_REPO/commits/$sha/pulls" 2>/dev/null || printf '[]')"
  # The PR title is the convention ("... (M-169)"); the body is the fallback.
  ident="$(printf '%s' "$pr" | jq -r '[.[0].title // "", .[0].body // ""] | join("\n")' 2>/dev/null \
    | grep -oE 'M-[0-9]+' | head -1 || true)"
  [ -n "$ident" ] || return 1
  printf '%s' "$ident"
}

# ---------------------------------------------------------------------------
# Evidence: latest.md plus the reporter autopilot's webhook
# ---------------------------------------------------------------------------
# This host holds the Owner's CLI token, so a comment posted from here would
# carry the Owner's name. It must not: evidence comments are posted by the
# "lane-z deploy reporter" autopilot under its own agent identity (Architect,
# 2026-10-30). The tick writes latest.md and pokes that autopilot's webhook;
# the URL is a credential, so it lives in a 0600 file — never in the repo, the
# log, or a comment. A webhook that cannot be reached leaves the evidence on
# disk and turns the tick red.

CARD=""
REPORT_KEY_SUFFIX=""

write_report() { # $1 = body file; sets CARD
  local body="$1" out="$AUTODEPLOY_REPORT_DIR/latest.md" tmp
  CARD="$(resolve_card "$SHA" || true)"
  [ -n "$CARD" ] || log "no merged PR with an M-NNN reference for $SHA; latest.md names no card"
  mkdir -p "$AUTODEPLOY_REPORT_DIR"
  tmp="$out.tmp.$$"
  {
    printf 'card: %s\n' "$CARD"
    printf 'sha: %s\n' "$SHA"
    printf 'generated: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    printf -- '---\n'
    cat "$body"
  } > "$tmp"
  chmod 0644 "$tmp"
  mv "$tmp" "$out"
  log "evidence written to $out (card ${CARD:-none})"
}

notify_reporter() { # no args; uses CARD. Non-zero means the evidence was not delivered.
  local url attempt=1
  if [ -z "$CARD" ]; then
    log "no card to notify; the evidence stays at $AUTODEPLOY_REPORT_DIR/latest.md"
    return 0
  fi
  if [ ! -s "$AUTODEPLOY_WEBHOOK_FILE" ]; then
    log "no reporter webhook at $AUTODEPLOY_WEBHOOK_FILE; evidence stays at $AUTODEPLOY_REPORT_DIR/latest.md"
    return 1
  fi
  url="$(tr -d '\r\n' < "$AUTODEPLOY_WEBHOOK_FILE")"
  while :; do
    if curl -fsS --max-time 15 -X POST -H 'Content-Type: application/json' \
         -H "Idempotency-Key: autodeploy-${SHA:0:9}-$RUN_ID$REPORT_KEY_SUFFIX" \
         -d "{\"card\":\"$CARD\",\"sha\":\"$SHA\"}" "$url" >/dev/null; then
      log "reporter autopilot notified for $CARD"
      return 0
    fi
    if [ "$attempt" -ge 3 ]; then
      log "reporter webhook failed after 3 attempts; evidence stays at $AUTODEPLOY_REPORT_DIR/latest.md"
      return 1
    fi
    attempt=$((attempt + 1))
    sleep 5
  done
}

report() { # $1 = green|red
  # A dry run is not a deploy: it must never leave evidence behind.
  local kind="$1" body="$LANE_ROOT/data/autodeploy-comment.md" dur applied plugin_note
  dur=$(( $(date +%s) - STARTED ))
  applied="$( [ -s "$LANE_ROOT/data/autodeploy-migrations.applied" ] && paste -sd', ' "$LANE_ROOT/data/autodeploy-migrations.applied" || true )"
  [ -n "$applied" ] || applied="none"
  plugin_note="$(cat "$LANE_ROOT/data/autodeploy-plugin.note" 2>/dev/null || printf 'unchanged')"
  daemon_note="running $(printf '%s' "$(daemon_health_json)" | jq -r '.cli_commit // "unknown"' 2>/dev/null || printf 'unknown')"
  if [ -f "$(daemon_refresh_pending_file)" ]; then
    daemon_note="refresh pending for $(cat "$(daemon_refresh_pending_file)" 2>/dev/null || printf 'unknown') (deferred, no active-task interruption)"
  fi

  if [ "$kind" = green ]; then
    {
      printf '**[autodeploy]** lane z is on `%s`\n\n' "${SHA:0:9}"
      printf -- '- version: `%s` (built %s)\n' "$(release_version)" "${BUILT_AT:-unknown}"
      printf -- '- CI: [run %s](%s), build %s\n' "$RUN_ID" "${RUN_URL:-n/a}" "${BUILD_TIME:-unknown}"
      printf -- '- migrations applied: %s\n' "$applied"
      printf -- '- health: `/multica/health` commit `%s`, `/multica/healthz` ok\n' "${LANE_COMMIT:-$SHA}"
      printf -- '- plugin: %s\n' "$plugin_note"
      printf -- '- daemon: %s\n' "$daemon_note"
      printf -- '- DB backup: `%s` (never auto-restored)\n' "${DUMP:-none taken}"
      printf -- '- disk: `/mnt/workspace` %sG free before, %sG after\n' "$DF_BEFORE" "$(free_gb)"
      printf -- '- deploy took %ss\n' "$dur"
    } > "$body"
  elif [ "$kind" = plugin-red ]; then
    {
      printf '**[autodeploy]** lane z backend is UP on `%s`, but dsh-plugin sync FAILED (not rolled back; retrying next tick)\n\n' "${SHA:0:9}"
      printf -- '- failed in step: `%s` — %s\n' "$STEP" "$FAIL_REASON"
      printf -- '- plugin: %s\n' "$plugin_note"
      printf -- '- CI: [run %s](%s)\n' "$RUN_ID" "${RUN_URL:-n/a}"
      printf -- '- log: `%s`\n' "$LOG_FILE"
    } > "$body"
  else
    {
      printf '**[autodeploy]** lane z deploy of `%s` FAILED — rolled back to `%s`\n\n' "${SHA:0:9}" "$(release_sha)"
      printf -- '- failed in step: `%s` — %s\n' "$STEP" "$FAIL_REASON"
      printf -- '- CI: [run %s](%s)\n' "$RUN_ID" "${RUN_URL:-n/a}"
      printf -- '- migrations applied before the failure: %s\n' "$applied"
      printf -- '- DB dump (for a human; NOT restored automatically): `%s`\n' "${DUMP:-none taken}"
      printf -- '- log: `%s`\n' "$LOG_FILE"
    } > "$body"
  fi

  if [ "$DRILL_FAIL_HEALTH" = 1 ]; then
    log "drill: report not delivered. Body follows:"
    sed 's/^/  | /' "$body"
    return 0
  fi
  write_report "$body"
  rm -f "$body"
  # M-1381: the webhook drops a repeated key. plugin-red needs its own, so
  # per-tick retries post once and the later green is still delivered.
  REPORT_KEY_SUFFIX=""
  [ "$kind" != plugin-red ] || REPORT_KEY_SUFFIX="-plugin-red"
  # A failed notification never fails the deploy: report() must not hand a
  # healthy lane to the ERR trap and roll it back. It only marks the tick red.
  notify_reporter || REPORT_FAILED=1
  return 0
}

prune_backups() {
  local keep="${AUTODEPLOY_BACKUP_KEEP_COUNT:-10}" running running_prefix dump name rest dump_sha dump_time
  local retained=0
  local -a dumps=()
  if ! [[ "$keep" =~ ^[0-9]+$ ]] || [ "$keep" -lt 1 ]; then
    log "invalid AUTODEPLOY_BACKUP_KEEP_COUNT='$keep'; retaining backups"
    return 0
  fi
  running="$(release_sha)"
  running_prefix="${running:0:9}"
  mapfile -t dumps < <(find "$AUTODEPLOY_BACKUP_DIR" -maxdepth 1 -type f -name 'multica_z-pre-*.dump' \
    -printf '%T@ %p\n' 2>/dev/null | sort -rn | cut -d' ' -f2-)
  for dump in "${dumps[@]}"; do
    name="${dump##*/}"
    if [ -n "$running_prefix" ] && [[ "$name" == "multica_z-pre-${running_prefix}-"*.dump ]]; then
      log "keeping backup for running release: $name"
      if [ "$retained" -lt "$keep" ]; then retained=$((retained + 1)); fi
      continue
    fi
    if [ "$retained" -lt "$keep" ]; then
      retained=$((retained + 1))
      continue
    fi
    if [ "$DRY_RUN" = 1 ]; then
      log "dry-run: would prune old backup $name"
      continue
    fi
    rm -f -- "$dump"
    rest="${name#multica_z-pre-}"
    dump_sha="${rest%%-*}"
    dump_time="${rest#*-}"
    dump_time="${dump_time%.dump}"
    rm -f -- "$AUTODEPLOY_BACKUP_DIR/multica_z-pre-${dump_sha}-migrations-${dump_time}.txt"
    log "pruned old backup $name"
  done
}

# ---------------------------------------------------------------------------
# Lock + guards
# ---------------------------------------------------------------------------

exec 9>"$LANE_ROOT/data/autodeploy.lock"
if ! flock -n 9; then
  log "another deploy holds the lock; skipping this tick"
  exit 0
fi

STARTED=$(date +%s)
DF_BEFORE=$(free_gb)
log "start: lane z on $(release_sha) ($(release_version)), /mnt/workspace ${DF_BEFORE}G free"

step "resolve-target"
if [ -n "$FORCE_SHA" ]; then
  SHA="$FORCE_SHA"
  RUN_ID="$(run_for_sha "$SHA")"
  [ -n "$RUN_ID" ] || fail "no successful push run of $AUTODEPLOY_WORKFLOW on $AUTODEPLOY_BRANCH for $SHA"
  RUN_JSON="$(gh run view "$RUN_ID" --repo "$AUTODEPLOY_REPO" --json headSha,url,createdAt,updatedAt,conclusion)"
else
  # M-556: follow the production pin, never the branch head. When the pin is
  # unreachable the lane keeps running its current release — a deploy nobody
  # can tie to production must not start.
  PIN_SHA="$(release_pin_sha)"
  [ -n "$PIN_SHA" ] || { log "production pin unreachable; skipping this tick (lane keeps running $(release_sha))"; exit 0; }
  SHA="$PIN_SHA"
  RUN_ID="$(run_for_sha "$SHA")"
  [ -n "$RUN_ID" ] || { log "no successful push run of $AUTODEPLOY_WORKFLOW for pinned $SHA yet; skipping this tick"; exit 0; }
  RUN_JSON="$(gh run view "$RUN_ID" --repo "$AUTODEPLOY_REPO" --json headSha,url,createdAt,updatedAt,conclusion)"
fi
RUN_URL="$(printf '%s' "$RUN_JSON" | jq -r '.url // empty')"
RUN_STARTED="$(printf '%s' "$RUN_JSON" | jq -r '.createdAt // empty')"
RUN_ENDED="$(printf '%s' "$RUN_JSON" | jq -r '.updatedAt // empty')"
if [ -n "$RUN_STARTED" ] && [ -n "$RUN_ENDED" ]; then
  BUILD_TIME="$(( ( $(date -d "$RUN_ENDED" +%s) - $(date -d "$RUN_STARTED" +%s) ) / 60 ))m$(( ( $(date -d "$RUN_ENDED" +%s) - $(date -d "$RUN_STARTED" +%s) ) % 60 ))s"
else
  BUILD_TIME="unknown"
fi

if [ "$DRY_RUN" = 1 ] && [ "$(release_sha)" = "$SHA" ]; then
  log "dry-run: lane z already runs ${SHA:0:9} (run $RUN_ID); a real tick exits here"
  exit 0
fi

if [ "$(release_sha)" = "$SHA" ]; then
  log "lane z already runs $SHA; backend is current"
  # M-1014: the backend being on the pin is not the whole release. When a
  # previous tick switched the backend but never completed the dsh-plugin
  # step, the marker is still set: finish that step now instead of no-oping.
  if [ -f "$(plugin_pending_file)" ] && [ "$(cat "$(plugin_pending_file)" 2>/dev/null || true)" = "$SHA" ]; then
    step "plugin"
    ART="$LANE_ROOT/artifacts/$SHA"
    mkdir -p "$ART"
    if download_plugin_artifact "$SHA" "$RUN_ID" && apply_plugin_bundle "$SHA"; then
      clear_plugin_pending
      rm -rf "$ART"
      log "pending plugin sync for ${SHA:0:9} complete"
      if remote_dsh_z_enabled; then
        report green
      fi
    else
      log "pending plugin sync for ${SHA:0:9} failed; keeping the marker to retry next tick"
      if remote_dsh_z_enabled; then
        FAIL_REASON="pending plugin sync for ${SHA:0:9} failed"
        report plugin-red
      fi
      exit 1
    fi
  fi
  # M-301: a previous deploy may have deferred the daemon refresh because a
  # task was running. Complete it now (no interruption) so the daemon advances
  # to the deployed release without a manual restart.
  # M-1219: skip entirely when disabled or masked (no health wait, no fail).
  if ! daemon_unit_managed; then
    log "daemon refresh skipped (disabled or masked; one daemon per host)"
    exit 0
  fi
  if daemon_runs_release "$(daemon_health_json)" "$SHA" && [ ! -f "$(daemon_refresh_pending_file)" ]; then
    log "daemon z already running ${SHA:0:9}; nothing to do"
    exit 0
  fi
  step "daemon-refresh"
  refresh_lane_daemon_after_deploy "$SHA" || exit 1
  log "daemon refresh complete for ${SHA:0:9}"
  exit 0
fi

if [ -f "$LANE_ROOT/data/autodeploy.failed" ] && [ "$(cat "$LANE_ROOT/data/autodeploy.failed")" = "$SHA" ]; then
  log "$SHA already failed on this host; not retrying (rm $LANE_ROOT/data/autodeploy.failed to allow it)"
  exit 0
fi

RUNNING_SHA="$(release_sha)"
if [ -n "$RUNNING_SHA" ] && [ "$RUNNING_SHA" != "none" ]; then
  if ! COMPARE_JSON="$(gh api "repos/$AUTODEPLOY_REPO/compare/$RUNNING_SHA...$SHA" 2>/dev/null)"; then
    log "could not compare target $SHA with running release $RUNNING_SHA; skipping"
    exit 0
  fi
  COMPARE_STATUS="$(printf '%s' "$COMPARE_JSON" | jq -r '.status // empty' 2>/dev/null || true)"
  case "$COMPARE_STATUS" in
    ahead|identical) ;;
    behind|diverged)
      log "target is behind running release; skipping"
      exit 0
      ;;
    *)
      log "target is behind running release; skipping (compare status: ${COMPARE_STATUS:-unknown})"
      exit 0
      ;;
  esac
fi

ART="$LANE_ROOT/artifacts/$SHA"
if [ "$DRY_RUN" = 1 ]; then
  log "dry-run: production pin is ${SHA:0:9} (run $RUN_ID, $RUN_URL)"
  log "dry-run: lane z runs $(release_sha) ($(release_version))"
  log "dry-run: artifacts in run $RUN_ID:"
  gh api "repos/$AUTODEPLOY_REPO/actions/runs/$RUN_ID/artifacts" \
    --jq '.artifacts[] | "  - \(.name) \(.size_in_bytes / 1048576 | floor) MB"' 2>/dev/null || log "  (artifact list unavailable)"
  log "dry-run: would download to $ART, back up the DB to $AUTODEPLOY_BACKUP_DIR, install releases/${SHA:0:9}, migrate, switch current, restart $MULTICA_BE_Z_UNIT,"
  log "dry-run: would sync the plugin bundle and restart $DSH_Z_WEB_UNIT only if its content changed, then assert health and comment on $(resolve_card "$SHA" || printf 'no card')"
  web_unit_enabled "$DSH_Z_WEB_UNIT" \
    || log "dry-run: $DSH_Z_WEB_UNIT is disabled; plugin/sidebar-right changes would install without a restart"
  if [ -n "${LANE_WEB_UNIT:-}" ]; then
    log "dry-run: would install web-dist-$SHA into lane-web/releases/${SHA:0:9} and restart $LANE_WEB_UNIT on :${LANE_WEB_PORT:-3190}"
  fi
  log "dry-run: disk ${DF_BEFORE}G free (refuse below ${AUTODEPLOY_MIN_FREE_GB}G), keeping $AUTODEPLOY_KEEP_RELEASES releases"
  # M-482: the dry run fails when the migrate target differs from the serving
  # DB, so a missing mmx-switch.env surfaces here instead of in production.
  # The template carries a PASSWORD placeholder; the guard compares endpoints
  # only, so no secret is needed.
  assert_migrate_target_matches_serving_db "${MULTICA_Z_DSN_TEMPLATE:-}" \
    || { log "dry-run: migrate target does not match the serving DB"; exit 1; }
  prune_backups
  exit 0
fi

# ---------------------------------------------------------------------------
# Deploy
# ---------------------------------------------------------------------------

step "disk-guard"
if [ "$DF_BEFORE" -lt "$AUTODEPLOY_MIN_FREE_GB" ]; then
  fail "/mnt/workspace has ${DF_BEFORE}G free, below the ${AUTODEPLOY_MIN_FREE_GB}G floor; refusing to download"
fi

step "download"
PREV_REL="$(readlink -f "$LANE_ROOT/multica-be/current" 2>/dev/null || true)"
rm -rf "$ART"; mkdir -p "$ART/multica-be"
log "downloading multica-be-$SHA"
gh run download "$RUN_ID" --repo "$AUTODEPLOY_REPO" -n "multica-be-$SHA" -D "$ART/multica-be"
# The dsh-plugin bundle is resolved at the plugin step (M-1014): a push that
# touches nothing under packages/ has no artifact, so it falls back to the
# newest ancestor that built one.
# The lane board web (M-132 A) is the default-brand apps/web build. Like the
# plugin it is optional: a push that never runs the frontend job keeps the
# installed board.
WEB_PRESENT=0
if [ -n "${LANE_WEB_UNIT:-}" ] \
  && gh run download "$RUN_ID" --repo "$AUTODEPLOY_REPO" -n "web-dist-$SHA" -D "$ART/web" 2>/dev/null; then
  WEB_PRESENT=1
fi

step "verify-artifact"
[ -x "$ART/multica-be/bin/server" ] || fail "multica-be artifact has no bin/server"
[ -d "$ART/multica-be/migrations" ] || fail "multica-be artifact has no migrations/"
ART_SHA="$(jq -r '.sha // empty' "$ART/multica-be/release.json")"
BUILT_AT="$(jq -r '.builtAt // "unknown"' "$ART/multica-be/release.json")"
log "artifact verified: sha $SHA, built $BUILT_AT"
if [ "$WEB_PRESENT" = 1 ]; then
  [ -f "$ART/web/apps/web/.next/standalone/apps/web/server.js" ] \
    || fail "web-dist artifact has no standalone apps/web/server.js"
fi

step "supersede-check"
if [ -z "$FORCE_SHA" ]; then
  NOW_PINNED="$(release_pin_sha)"
  if [ "$NOW_PINNED" != "$SHA" ]; then
    log "production pin moved (${SHA:0:9} -> ${NOW_PINNED:0:9}) while downloading; dropping $SHA for the next tick"
    rm -rf "$ART"
    exit 0
  fi
fi

step "backup"
# M-482: fail before touching anything when the backup/migrate target is not
# the DB the lane serves (wrong side of the MMX switch).
assert_migrate_target_matches_serving_db "${MULTICA_Z_DSN_TEMPLATE:-}" || fail "backup target is not the serving DB"
TS="$(date -u +%Y%m%dT%H%M%SZ)"
DUMP="$AUTODEPLOY_BACKUP_DIR/multica_z-pre-${SHA:0:9}-$TS.dump"
MIG_LIST_PRE="$AUTODEPLOY_BACKUP_DIR/multica_z-pre-${SHA:0:9}-migrations-$TS.txt"
log "dumping $MULTICA_Z_DB_NAME to $DUMP"
podman exec "$MULTICA_Z_DB_CONTAINER" pg_dump -U hydra -Fc "$MULTICA_Z_DB_NAME" > "$DUMP"
[ -s "$DUMP" ] || fail "pg_dump produced an empty file"
podman exec "$MULTICA_Z_DB_CONTAINER" psql -U hydra -d "$MULTICA_Z_DB_NAME" -tAc \
  'select version from schema_migrations order by version' | sed '/^$/d' | sort > "$MIG_LIST_PRE"
log "backup ok: $(du -h "$DUMP" | cut -f1), $(wc -l < "$MIG_LIST_PRE") migrations recorded"

step "install-release"
# Stage to a temp dir, never the live release dir: a failed copy or failed
# verification must leave the running release (and the previous SHA's dir)
# byte-identical. The temp dir becomes the release only at the switch.
REL="$LANE_ROOT/multica-be/releases/$SHA"
rm -rf "$REL.tmp.$$"; mkdir -p "$REL.tmp.$$"
cp -a "$ART/multica-be/." "$REL.tmp.$$"
[ -x "$REL.tmp.$$/bin/server" ] || fail "staged backend release has no bin/server"
[ -f "$REL.tmp.$$/release.json" ] || fail "staged backend release has no release.json"
: > "$REL.tmp.$$/.complete"
log "backend release staged at $REL.tmp.$$"
step "migrate"
# Migrate from the STAGED backend tree (identical content to the future
# release dir): migrations must succeed before any live path moves.
# shellcheck source=/dev/null
if [ -f "$LANE_RUNTIME_ENV" ]; then . "$LANE_RUNTIME_ENV"; fi
[ -n "${MULTICA_Z_DB_PASSWORD:-}" ] || fail "no MULTICA_Z_DB_PASSWORD in $LANE_RUNTIME_ENV"
[ -n "${MULTICA_Z_DEV_CODE:-}" ] || fail "no MULTICA_Z_DEV_CODE in $LANE_RUNTIME_ENV"
DSN="${MULTICA_Z_DSN_TEMPLATE:?MULTICA_Z_DSN_TEMPLATE is not set}"
DSN="${DSN/PASSWORD/$MULTICA_Z_DB_PASSWORD}"
# M-482: refuse to migrate when the target is not the DB the lane serves
# (e.g. multica_z @ 5432 while the switched lane serves multica_mmx @ 55434).
assert_migrate_target_matches_serving_db "$DSN" || fail "migrate target is not the serving DB"
( cd "$REL.tmp.$$" && DATABASE_URL="$DSN" "$REL.tmp.$$/bin/migrate" up )
podman exec "$MULTICA_Z_DB_CONTAINER" psql -U hydra -d "$MULTICA_Z_DB_NAME" -tAc \
  'select version from schema_migrations order by version' | sed '/^$/d' | sort > "$LANE_ROOT/data/autodeploy-migrations.post"
comm -13 "$MIG_LIST_PRE" "$LANE_ROOT/data/autodeploy-migrations.post" > "$LANE_ROOT/data/autodeploy-migrations.applied" || true
log "migrations applied: $( [ -s "$LANE_ROOT/data/autodeploy-migrations.applied" ] && paste -sd', ' "$LANE_ROOT/data/autodeploy-migrations.applied" || echo none)"

step "switch"
# Promote the staged dir to the live release dir first, then flip. Before this
# point nothing live has moved: PREV_* markers are recorded here, and a
# failure anywhere above leaves current/previous releases untouched.
# promote_staged never merges into an existing directory (see its contract):
# a same-SHA retry or rollback-then-redeploy replaces the stale tree instead
# of nesting inside it, and a failed promotion restores the prior tree.
promote_staged "$REL" "$REL.tmp.$$" || fail "could not promote backend release $REL"
# The flip is what makes this a switch, so the rollback marker goes on first.
SWITCHED=1
printf '%s\n' "$PREV_REL" > "$LANE_ROOT/multica-be/previous-release"
# M-1014: this release still owes the dsh-plugin step. The marker is cleared
# only once the plugin bundle installs (or is proven unchanged), so a failure
# later in the tick is retried on the next one even though current already
# names this SHA.
mark_plugin_pending "$SHA"

render_backend_unit "$REL" || fail "could not point $MULTICA_BE_Z_UNIT at releases/${SHA:0:9}"
[ "$(readlink -f "$LANE_ROOT/multica-be/current")" = "$REL" ] || fail "current does not resolve to $REL"
UNIT_REL="$(unit_release)"
[ "$UNIT_REL" = "$LANE_ROOT/multica-be/current" ] \
  || fail "$MULTICA_BE_Z_UNIT runs '$UNIT_REL', not the current symlink"
log "$MULTICA_BE_Z_UNIT -> current -> releases/${SHA:0:9}; restarting"
systemctl --user restart "$MULTICA_BE_Z_UNIT"

step "health"
assert_health "$SHA" || fail "health check failed after the switch"

# M-1014: the plugin sync runs before the lane-web step so a slow or failing
# board web can no longer skip the dsh-z plugin (the drift that left dsh-z on
# d8b32f4c0 while the backend and web were on 732dfd6d4).
# M-1381: in remote mode, a server-01 / plugin / served-SHA failure must NOT
# roll back the server-00 backend or write autodeploy.failed. Keep the pending
# marker, report plugin-red, and exit 1 after the remaining backend steps.
PLUGIN_FAILED=0
PLUGIN_FAIL_REASON=""
step "plugin"
if download_plugin_artifact "$SHA" "$RUN_ID" && apply_plugin_bundle "$SHA"; then
  clear_plugin_pending
elif remote_dsh_z_enabled; then
  PLUGIN_FAILED=1
  PLUGIN_FAIL_REASON="could not sync or verify dsh-plugin bundle for $SHA in $DSH_Z_REMOTE_HOST/$DSH_Z_REMOTE_CONTAINER"
  log "plugin sync failed in remote mode (keeping backend on ${SHA:0:9} and pending marker for retry)"
else
  fail "could not sync the dsh-plugin bundle for $SHA"
fi

step "lane-web"
# M-132 A: the :3190 board follows the backend. Install the same SHA's
# web-dist and restart lane-web-z.service. The backend is already healthy at
# this point, so a broken web install fails the tick (and rolls back) rather
# than leaving a board that silently serves an older release.
if [ -n "${LANE_WEB_UNIT:-}" ] && [ "$WEB_PRESENT" = 1 ]; then
  if [ -f "$LANE_RUNTIME_ENV" ]; then . "$LANE_RUNTIME_ENV"; fi
  install_lane_web "$SHA" "$ART/web" || fail "could not install lane web $SHA"
elif [ -n "${LANE_WEB_UNIT:-}" ]; then
  log "no web-dist artifact in run $RUN_ID; keeping the installed lane board"
else
  log "LANE_WEB_UNIT unset; not managing a lane board web"
fi

step "daemon-refresh"
# M-301: ordinary autodeploy must refresh the z daemon so session logic becomes
# active on the deployed build. Safe: never interrupts an active task (defers
# and retries). A deferral is not a deploy failure — the lane backend is healthy
# and the daemon's auto-reload/M-232 recovery handles the eventual restart.
# M-1219: one daemon per host — skip when disabled or masked (no health wait/fail).
if ! daemon_unit_managed; then
  log "daemon refresh skipped (disabled or masked; one daemon per host)"
else
  if ! refresh_lane_daemon_after_deploy "$SHA"; then
    health="$(daemon_health_json)"
    if daemon_is_idle "$health"; then
      fail "daemon refresh did not reach ${SHA:0:9} after restart"
    fi
    log "daemon refresh deferred (busy); deploy remains healthy, will retry next tick"
  fi
fi

# pnpm can replace the published sidebar-right package during profile repair.
# Reapply the lane's checked-out fork on every deploy tick; restart the web only
# when package contents changed. Backup and rollback details live in lane-lib.
step "sidebar-right-profile"
if ensure_sidebar_right_profile; then
  if [ "${SIDEBAR_RIGHT_PROFILE_CHANGED:-0}" = 1 ]; then
    if ! web_unit_enabled "$DSH_Z_WEB_UNIT"; then
      log "sidebar-right fork reapplied; skipping restart of disabled $DSH_Z_WEB_UNIT"
    else
      restart_web_unit "$DSH_Z_WEB_UNIT" "sidebar-right repair" || fail "lane web did not stabilize after sidebar-right repair"
      assert_health "$SHA" || fail "health check failed after sidebar-right repair"
    fi
  fi
else
  fail "could not restore the sidebar-right fork in the web profile"
fi

step "cleanup"
rm -rf "$ART"
prune_releases
prune_lane_web_releases
prune_backups
rm -f "$LANE_ROOT/data/autodeploy.failed"

step "report"
if [ "$PLUGIN_FAILED" = 1 ]; then
  STEP="plugin"
  FAIL_REASON="$PLUGIN_FAIL_REASON"
  report plugin-red
  log "backend is UP on ${SHA:0:9} but plugin sync failed; pending marker kept for retry"
  exit 1
fi
report green
log "done in $(( $(date +%s) - STARTED ))s; /mnt/workspace $(free_gb)G free (was ${DF_BEFORE}G)"
if [ "$REPORT_FAILED" = 1 ]; then
  # The lane is healthy, so this must not roll back — but a deploy nobody was
  # told about is a failed tick, and the unit status is how that surfaces.
  log "deploy is UP but the evidence comment was not delivered; latest.md holds it"
  exit 1
fi
