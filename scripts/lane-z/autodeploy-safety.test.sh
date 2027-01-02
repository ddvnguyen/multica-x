#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SANDBOX="$REPO_ROOT/.autodeploy-safety-test.$$"
trap 'rm -rf "$SANDBOX"' EXIT
mkdir -p "$SANDBOX/bin" "$SANDBOX/mock-bin"
cp "$REPO_ROOT/scripts/lane-z/autodeploy.sh" "$REPO_ROOT/scripts/lane-z/rollback.sh" "$REPO_ROOT/scripts/lane-z/lane-lib.sh" "$SANDBOX/bin/"
# Operators run rollback.sh directly; without a bash shebang it would run
# under the caller's shell (M-451 Architect gate).
test "$(head -1 "$REPO_ROOT/scripts/lane-z/rollback.sh")" = '#!/usr/bin/env bash'
cat > "$SANDBOX/bin/dsh-z.env" <<'EOF'
LANE_ROOT="$TEST_LANE_ROOT"
AUTODEPLOY_LOG_DIR="$TEST_LANE_ROOT/logs"
AUTODEPLOY_BACKUP_DIR="$TEST_LANE_ROOT/backups"
AUTODEPLOY_REPORT_DIR="$TEST_LANE_ROOT/reports"
AUTODEPLOY_WEBHOOK_FILE="$TEST_LANE_ROOT/webhook"
AUTODEPLOY_REPO=ddvnguyen/multica-x
AUTODEPLOY_BRANCH=multica-moct
AUTODEPLOY_WORKFLOW=CI
AUTODEPLOY_PIN_REF=production
AUTODEPLOY_MIN_FREE_GB=0
AUTODEPLOY_KEEP_RELEASES=5
AUTODEPLOY_BACKUP_KEEP_COUNT=10
MULTICA_BE_Z_UNIT=multica-be-z.service
DSH_Z_WEB_UNIT=dsh-z.service
DSH_Z_PLUGIN_BUNDLE="$TEST_LANE_ROOT/bundles/plugin"
MULTICA_BE_Z_PORT=3180
MULTICA_Z_DB_NAME=multica_z
MULTICA_Z_DB_CONTAINER=multica-z-db
MULTICA_Z_DB_HOST=127.0.0.1
MULTICA_Z_DB_PORT=5432
MULTICA_Z_DSN_TEMPLATE=postgres://multica_z:PASSWORD@127.0.0.1:5432/multica_z?sslmode=disable
EOF

cat > "$SANDBOX/mock-bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
case "$1 $2" in
  "run list")
    if [ -n "${TEST_PLUGIN_ANCESTOR:-}" ]; then
      printf '[{"headSha":"%s","databaseId":123},{"headSha":"%s","databaseId":124}]\n' "$TEST_TARGET_SHA" "$TEST_PLUGIN_ANCESTOR"
    else
      printf '[{"headSha":"%s","databaseId":123,"createdAt":"2026-11-15T00:00:00Z","updatedAt":"2026-11-15T00:01:00Z","url":"https://example.invalid/run/123"}]\n' "$TEST_TARGET_SHA"
    fi
    ;;
  "api "*)
    case "${2:-}" in
      repos/*/git/ref/tags/*)
        [ "${TEST_PIN_FAIL:-0}" = 0 ] || exit 1
        printf '{"object":{"sha":"%s"}}\n' "$TEST_TARGET_SHA"
        ;;
      repos/*/compare/*)
        [ "${TEST_COMPARE_ERROR:-0}" = 0 ] || exit 1
        printf '{"status":"%s"}\n' "$TEST_COMPARE_STATUS"
        ;;
      repos/*/actions/runs/*/artifacts)
        # Per-run artifact list, with the caller's --jq name filter applied:
        # run 123 is the target run (its dsh-plugin artifact exists unless
        # TEST_PLUGIN_MISSING=1), run 124 is the ancestor run carrying
        # dsh-plugin-$TEST_PLUGIN_ANCESTOR. Printing the ancestor name for
        # run 123 too made download_plugin_artifact's absent-check see the
        # target artifact as present, so the fallback never ran (M-1014).
        rid="$(printf '%s' "$2" | sed -n 's#.*/actions/runs/\([0-9][0-9]*\)/artifacts#\1#p')"
        want=""; prev=""
        for arg in "$@"; do
          if [ "$prev" = "--jq" ]; then want="$arg"; fi
          prev="$arg"
        done
        want_name="$(printf '%s' "$want" | sed -n 's/.*select(\.name == "\([^"]*\)").*/\1/p')"
        arts=""
        case "$rid" in
          123)
            if [ "${TEST_PLUGIN_MISSING:-0}" != 1 ]; then arts="dsh-plugin-$TEST_TARGET_SHA"; fi
            ;;
          124)
            if [ -n "${TEST_PLUGIN_ANCESTOR:-}" ]; then arts="dsh-plugin-$TEST_PLUGIN_ANCESTOR"; fi
            ;;
        esac
        if [ -n "$want_name" ]; then
          case " $arts " in *" $want_name "*) printf '%s\n' "$want_name" ;; esac
        elif [ -n "$arts" ]; then
          printf '%s\n' "$arts"
        else
          printf '{"artifacts":[]}\n'
        fi
        ;;
      repos/*/commits/*/pulls) printf '%s\n' "${TEST_PULLS:-[]}" ;;
      *) printf '{}\n' ;;
    esac
    ;;
  "run download")
    [ "${TEST_FAIL_DOWNLOAD:-0}" = 0 ] || exit 1
    # Materialize a fake tree per artifact name so verify-artifact and the
    # staged install exercise real files: the backend gets bin/server,
    # migrations and release.json.
    dest="${*: -1}"
    name=""
    for arg in "$@"; do
      case "$arg" in -n) want_name=1;; *) [ "${want_name:-0}" = 1 ] && { name="$arg"; want_name=0; };; esac
    done
    sha="${name##*-}"
    case "$name" in
      multica-be-*)
        mkdir -p "$dest/bin" "$dest/migrations"
        printf '#!/bin/sh\nexit 0\n' > "$dest/bin/server"; chmod +x "$dest/bin/server"
        printf '#!/bin/sh\nexit 0\n' > "$dest/bin/migrate"; chmod +x "$dest/bin/migrate"
        # Lane CLI: the deployed daemon reports running this artifact's SHA,
        # idle — so the daemon-refresh gate passes with no restart and no poll.
        printf '#!/usr/bin/env bash\nprintf \x27{"status":"running","cli_commit":"%s","active_task_count":0}\x27\n' "$sha" > "$dest/bin/multica"
        chmod +x "$dest/bin/multica"
        printf '{"sha":"%s","version":"test","builtAt":"test"}\n' "$sha" > "$dest/release.json"
        ;;
      dsh-plugin-*)
        # M-1014: the target SHA may be backend-only (no dsh-plugin-$SHA
        # artifact); a test can force that so the ancestor fallback runs.
        if [ "${TEST_PLUGIN_MISSING:-0}" = 1 ] && [ "$sha" = "$TEST_TARGET_SHA" ]; then
          exit 1
        fi
        # Present in the run's artifact list but undownloadable: the deploy
        # must hard-fail the plugin step instead of falling back (M-1014).
        if [ "${TEST_PLUGIN_DOWNLOAD_FAIL:-0}" = 1 ] && [ "$sha" = "$TEST_TARGET_SHA" ]; then
          exit 1
        fi
        mkdir -p "$dest/lib"
        printf 'cost_model hour_quota local_power\n' > "$dest/lib/client.js"
        ;;
    esac
    ;;
  "run view") printf '{"headSha":"%s","url":"https://example.invalid/run/123","createdAt":"2026-11-15T00:00:00Z","updatedAt":"2026-11-15T00:01:00Z","conclusion":"success"}\n' "$TEST_TARGET_SHA" ;;
  *) printf 'unexpected gh call: %s\n' "$*" >&2; exit 2 ;;
esac
EOF
chmod +x "$SANDBOX/mock-bin/gh"
cat > "$SANDBOX/mock-bin/df" <<'EOF'
#!/usr/bin/env bash
printf 'Avail\n100G\n'
EOF
chmod +x "$SANDBOX/mock-bin/df"

CURRENT_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
TARGET_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
export PATH="$SANDBOX/mock-bin:$PATH" TEST_TARGET_SHA="$TARGET_SHA"
new_lane() {
  TEST_LANE_ROOT="$SANDBOX/lane-$1"
  export TEST_LANE_ROOT
  mkdir -p "$TEST_LANE_ROOT/multica-be/releases/current" "$TEST_LANE_ROOT/data" "$TEST_LANE_ROOT/backups"
  printf '{"sha":"%s","version":"test"}\n' "$CURRENT_SHA" > "$TEST_LANE_ROOT/multica-be/releases/current/release.json"
  ln -s "$TEST_LANE_ROOT/multica-be/releases/current" "$TEST_LANE_ROOT/multica-be/current"
  # The sidebar-right repair in the full deploy path needs the lane checkout
  # and the web profile's package directory to exist (M-503).
  mkdir -p "$TEST_LANE_ROOT/current/packages/client/ui-sidebar-right/lib" \
    "$TEST_LANE_ROOT/home/profiles/web/node_modules/@deepseek-ai"
  printf '{}\n' > "$TEST_LANE_ROOT/current/packages/client/ui-sidebar-right/package.json"
  printf 'fork\n' > "$TEST_LANE_ROOT/current/packages/client/ui-sidebar-right/lib/index.js"
}

# A stale green run exits successfully before artifacts, reports, or backup work.
new_lane older
export TEST_COMPARE_STATUS=behind TEST_COMPARE_ERROR=0 TEST_FAIL_DOWNLOAD=0
"$SANDBOX/bin/autodeploy.sh" --dry-run > "$SANDBOX/older.log" 2>&1
grep -q 'target is behind running release; skipping' "$SANDBOX/older.log"
! grep -q 'dry-run: artifacts in run' "$SANDBOX/older.log"
test ! -e "$TEST_LANE_ROOT/data/autodeploy-comment.md"
test -z "$(find "$TEST_LANE_ROOT/backups" -type f -print -quit)"
test -z "$(find "$TEST_LANE_ROOT/reports" -type f -print -quit 2>/dev/null || true)"

# A compare API outage is also a clean skip and never marks the target failed.
new_lane compare-error
export TEST_COMPARE_ERROR=1
"$SANDBOX/bin/autodeploy.sh" --dry-run > "$SANDBOX/compare-error.log" 2>&1
grep -q 'could not compare target .*; skipping' "$SANDBOX/compare-error.log"
test ! -e "$TEST_LANE_ROOT/data/autodeploy.failed"
export TEST_COMPARE_ERROR=0

# M-556: an unreachable production pin is a clean skip — the lane keeps its
# current release and never installs a SHA production does not have.
new_lane pin-unreachable
export TEST_PIN_FAIL=1
"$SANDBOX/bin/autodeploy.sh" --dry-run > "$SANDBOX/pin-unreachable.log" 2>&1
grep -q 'production pin unreachable; skipping' "$SANDBOX/pin-unreachable.log"
test ! -e "$TEST_LANE_ROOT/data/autodeploy.failed"
test -z "$(find "$TEST_LANE_ROOT/backups" -type f -print -quit)"
test -z "$(find "$TEST_LANE_ROOT/reports" -type f -print -quit 2>/dev/null || true)"
export TEST_PIN_FAIL=0

# A descendant target reaches dry-run planning and still touches no live service.
new_lane ahead
export TEST_COMPARE_STATUS=ahead
"$SANDBOX/bin/autodeploy.sh" --dry-run > "$SANDBOX/ahead.log" 2>&1
grep -q 'dry-run: production pin is' "$SANDBOX/ahead.log"
grep -q 'dry-run: would download' "$SANDBOX/ahead.log"
test ! -e "$TEST_LANE_ROOT/data/autodeploy-comment.md"
test -z "$(find "$TEST_LANE_ROOT/backups" -type f -print -quit)"

# The existing failed-SHA guard runs before compare or artifact lookup.
new_lane marked
printf '%s\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/data/autodeploy.failed"
"$SANDBOX/bin/autodeploy.sh" --dry-run > "$SANDBOX/marked.log" 2>&1
grep -q 'already failed on this host; not retrying' "$SANDBOX/marked.log"
! grep -q 'dry-run: artifacts in run' "$SANDBOX/marked.log"

# An actual deployment-path failure under mocks records the SHA centrally.
new_lane failed
export TEST_COMPARE_STATUS=ahead TEST_FAIL_DOWNLOAD=1
set +e
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/failed.log" 2>&1
rc=$?
set -e
test "$rc" -ne 0
test "$(cat "$TEST_LANE_ROOT/data/autodeploy.failed")" = "$TARGET_SHA"
# Full deploy path under mocks: staged installs, migration (mocked), switch,
# health (mocked), report. Only podman (DB), systemctl (units) and curl (HTTP)
# are mocked (plus df in mock-bin so autodeploy.sh does not require
# /mnt/workspace on ubuntu-latest) — jq, gh and the rest exercise production paths.
new_lane full
export TEST_COMPARE_STATUS=ahead TEST_FAIL_DOWNLOAD=0
mkdir -p "$SANDBOX/mock-full"
cat > "$SANDBOX/mock-full/podman" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  *"pg_dump"*) printf 'fake-dump\n' ;;
  *"select version from schema_migrations"*) printf '001\n' ;;
  *) exit 0 ;;
esac
MOCKEOF
# systemctl: restarts succeed; `unit_release` (`systemctl --user cat`) reports
# the ExecStart of whatever multica-be/current resolves to, like a unit file
# following the symlink would.
cat > "$SANDBOX/mock-full/systemctl" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
  *"show --property=MainPID"*) printf '1\n' ;;
  *"cat multica-be-z.service"*) printf 'ExecStart=%s/bin/server\n' "$TEST_LANE_ROOT/multica-be/current" ;;
  *) exit 0 ;;
esac
MOCKEOF
# curl: every health endpoint answers from the CURRENT lane state, like the
# real lane would — backend healthz ok. An unknown route is a 404 (curl -f's
# non-zero exit): the lane serves no /moct/status, so a gate that probes one
# must fail here instead of passing on a mock (M-458).
cat > "$SANDBOX/mock-full/curl" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
for a in "$@"; do
  case "$a" in "Idempotency-Key: "*) printf '%s\n' "$a" >> "$TEST_LANE_ROOT/webhook.log"; exit 0 ;; esac
done
url="${*: -1}"
case "$url" in
  *"/multica/healthz"*) printf '{"status":"ok"}\n' ;;
  *"/multica/health"*) printf '{"commit":"%s","status":"ok"}\n' "$(jq -r '.sha' "$TEST_LANE_ROOT/multica-be/current/release.json")" ;;
  *"/healthz"*) printf '{"status":"ok"}\n' ;;
  */) printf 'ok' ;;
  *) printf 'curl: (22) 404 %s\n' "$url" >&2; exit 22 ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-full/podman" "$SANDBOX/mock-full/systemctl" "$SANDBOX/mock-full/curl"
export PATH="$SANDBOX/mock-full:$SANDBOX/mock-bin:$PATH"
export LANE_RUNTIME_ENV="$TEST_LANE_ROOT/runtime.env"
export MULTICA_Z_DEV_CODE=123456 MULTICA_Z_DB_PASSWORD=test MULTICA_Z_PROFILE=z
export LANE_HOME="$TEST_LANE_ROOT/home"
export LANE_ROOT="$TEST_LANE_ROOT" MULTICA_Z_DB_CONTAINER=x MULTICA_Z_DSN_TEMPLATE='postgres://u:PASSWORD@h/db'
export MULTICA_Z_DB_NAME=multica_z AUTODEPLOY_BIN_DIR="$SANDBOX/bin"
export HOME="$SANDBOX/home-full"; mkdir -p "$HOME/.config/systemd/user"
# The artifact's lane CLI (see the mock above) reports the deployed SHA once
# the new release is live, so the daemon-refresh gate passes with no restart.
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/full.log" 2>&1
grep -q 'backend release staged' "$SANDBOX/full.log"
# The live tree flipped to the target SHA; the marker names the previous release.
test "$(readlink -f "$TEST_LANE_ROOT/multica-be/current")" = "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA"
test "$(cat "$TEST_LANE_ROOT/multica-be/previous-release")" = "$TEST_LANE_ROOT/multica-be/releases/current"
# The staged temp dir is gone.
test -z "$(find "$TEST_LANE_ROOT/multica-be/releases" -maxdepth 1 -name '*.tmp.*' -print -quit)"
grep -q "lane z is on \`${TARGET_SHA:0:9}\`" "$TEST_LANE_ROOT/reports/latest.md"
# The evidence must not claim a /moct/status that was never probed.
! grep -q 'moct/status' "$TEST_LANE_ROOT/reports/latest.md"


# M-1014: the full deploy now installs the dsh-plugin artifact (mock writes
# lib/client.js), clears the pending plugin marker, and records the note.
grep -q 'plugin bundle changed' "$SANDBOX/full.log"
grep -q 'cost_model hour_quota local_power' "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
test ! -e "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
grep -q 'plugin: updated' "$TEST_LANE_ROOT/reports/latest.md"

# M-1014: a backend-only production pin (no dsh-plugin-$SHA artifact) falls
# back to the newest ancestor commit whose run still has one, so dsh-z does
# not stay on a stale bundle.
new_lane plugin-fallback
export TEST_COMPARE_STATUS=ahead TEST_FAIL_DOWNLOAD=0
export TEST_PLUGIN_MISSING=1 TEST_PLUGIN_ANCESTOR=cccccccccccccccccccccccccccccccccccccccc
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/plugin-fallback.log" 2>&1
grep -q "using ancestor $TEST_PLUGIN_ANCESTOR" "$SANDBOX/plugin-fallback.log"
grep -q 'cost_model hour_quota local_power' "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
test ! -e "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
grep -q "lane z is on \`${TARGET_SHA:0:9}\`" "$TEST_LANE_ROOT/reports/latest.md"
unset TEST_PLUGIN_MISSING TEST_PLUGIN_ANCESTOR

# M-1014: if the target run DOES carry dsh-plugin-$SHA but the download
# fails, that is a hard plugin failure — no ancestor fallback (no
# downgrade), the pending marker stays for the next tick, and the installed
# bundle is left untouched.
new_lane plugin-download-fail
mkdir -p "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin"
printf '{"sha":"%s","version":"test","builtAt":"test"}\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/release.json"
printf '#!/usr/bin/env bash\nprintf \x27{"status":"running","cli_commit":"%s","active_task_count":0}\x27\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin/multica"
chmod +x "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin/multica"
rm -f "$TEST_LANE_ROOT/multica-be/current"
ln -s "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA" "$TEST_LANE_ROOT/multica-be/current"
printf '%s\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
mkdir -p "$TEST_LANE_ROOT/bundles/plugin/lib"
printf 'stale bundle\n' > "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
export TEST_PLUGIN_ANCESTOR=cccccccccccccccccccccccccccccccccccccccc TEST_PLUGIN_DOWNLOAD_FAIL=1
set +e
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/plugin-download-fail.log" 2>&1
rc=$?
set -e
test "$rc" -ne 0
grep -q "dsh-plugin-$TARGET_SHA present in run 123 but download failed" "$SANDBOX/plugin-download-fail.log"
! grep -q "using ancestor" "$SANDBOX/plugin-download-fail.log"
test "$(cat "$TEST_LANE_ROOT/data/autodeploy-plugin.pending")" = "$TARGET_SHA"
grep -q 'stale bundle' "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
unset TEST_PLUGIN_ANCESTOR TEST_PLUGIN_DOWNLOAD_FAIL

# M-1014: a deploy whose backend already switched to the pin but never ran the
# plugin step (pending marker set) is finished on the next tick: the plugin
# sync runs, the marker clears, and no backup/migrate/switch happens.
new_lane plugin-retry
mkdir -p "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin"
printf '{"sha":"%s","version":"test","builtAt":"test"}\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/release.json"
printf '#!/usr/bin/env bash\nprintf \x27{"status":"running","cli_commit":"%s","active_task_count":0}\x27\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin/multica"
chmod +x "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA/bin/multica"
rm -f "$TEST_LANE_ROOT/multica-be/current"
ln -s "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA" "$TEST_LANE_ROOT/multica-be/current"
printf '%s\n' "$TARGET_SHA" > "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
mkdir -p "$TEST_LANE_ROOT/bundles/plugin/lib"
printf 'stale bundle\n' > "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/plugin-retry.log" 2>&1
grep -q "pending plugin sync for ${TARGET_SHA:0:9} complete" "$SANDBOX/plugin-retry.log"
grep -q 'cost_model hour_quota local_power' "$TEST_LANE_ROOT/bundles/plugin/lib/client.js"
test ! -e "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
test -z "$(find "$TEST_LANE_ROOT/backups" -type f -print -quit)"

# M-458 regression: the post-switch gate passes with the lane web answering
# only /healthz, /multica/healthz and /multica/health. /moct/status is not a
# server route (the real one is authenticated under /multica/api/...), so it
# 404s; a reintroduced probe must fail here rather than on a healthy lane.
new_lane health-gate
mkdir -p "$SANDBOX/mock-gate"
cat > "$SANDBOX/mock-gate/curl" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
url="${*: -1}"
printf '%s\n' "$url" >> "$TEST_LANE_ROOT/curl.log"
case "$url" in
  *"/healthz") printf '{"status":"ok"}\n' ;;
  *"/multica/healthz") printf '{"status":"ok"}\n' ;;
  *"/multica/health") printf '{"commit":"%s"}\n' "$(jq -r '.sha' "$TEST_LANE_ROOT/multica-be/current/release.json")" ;;
  *) printf 'curl: (22) 404 %s\n' "$url" >&2; exit 22 ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-gate/curl"
export PATH="$SANDBOX/mock-gate:$SANDBOX/mock-bin:$PATH"
export MULTICA_BE_Z_PORT=3180 DRILL_FAIL_HEALTH=0
log() { printf '%s\n' "$*"; }
source "$SANDBOX/bin/lane-lib.sh"
sed -n '/^assert_health() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/assert-health-function.sh"
sed -n '/^remote_dsh_z_enabled() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh" >> "$SANDBOX/assert-health-function.sh"
source "$SANDBOX/assert-health-function.sh"
assert_health "$CURRENT_SHA"
test "$LANE_COMMIT" = "$CURRENT_SHA"
test -s "$TEST_LANE_ROOT/curl.log"
! grep -q 'moct/status' "$TEST_LANE_ROOT/curl.log"
export PATH="$SANDBOX/mock-bin:$PATH"

# Exercise the real pruning function with synthetic timestamps. The old dump
# for the running release survives alongside the two newest other dumps.
new_lane prune
export AUTODEPLOY_BACKUP_DIR="$TEST_LANE_ROOT/backups" AUTODEPLOY_BACKUP_KEEP_COUNT=2 DRY_RUN=0
log() { printf '%s\n' "$*"; }
source "$SANDBOX/bin/lane-lib.sh"
release_sha() { jq -r '.sha // "none"' "$TEST_LANE_ROOT/multica-be/current/release.json"; }
sed -n '/^prune_backups() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/prune-function.sh"
source "$SANDBOX/prune-function.sh"
backup() {
  local sha="$1" stamp="$2" file
  file="$TEST_LANE_ROOT/backups/multica_z-pre-${sha}-${stamp}.dump"
  : > "$file"
  : > "$TEST_LANE_ROOT/backups/multica_z-pre-${sha}-migrations-${stamp}.txt"
  touch -t "$3" "$file"
}
backup "${CURRENT_SHA:0:9}" 20261110T000000Z 202611100000
backup ccccccccc 20261111T000000Z 202611110000
backup ddddddddd 20261112T000000Z 202611120000
backup eeeeeeeee 20261113T000000Z 202611130000
prune_backups > "$SANDBOX/prune.log"
test -f "$TEST_LANE_ROOT/backups/multica_z-pre-${CURRENT_SHA:0:9}-20261110T000000Z.dump"
test -f "$TEST_LANE_ROOT/backups/multica_z-pre-ddddddddd-20261112T000000Z.dump"
test -f "$TEST_LANE_ROOT/backups/multica_z-pre-eeeeeeeee-20261113T000000Z.dump"
test ! -e "$TEST_LANE_ROOT/backups/multica_z-pre-ccccccccc-20261111T000000Z.dump"
test ! -e "$TEST_LANE_ROOT/backups/multica_z-pre-ccccccccc-migrations-20261111T000000Z.txt"

# M-746: a disabled web unit is never restarted; a crash-looping one fails
# the restart. Sourced helpers run against a mocked systemctl; the settle
# window is 0 so the tests assert the logic, not the sleep.
log() { printf '%s\n' "$*"; }
source "$SANDBOX/bin/lane-lib.sh"
mkdir -p "$SANDBOX/mock-m746"
cat > "$SANDBOX/mock-m746/systemctl" <<'MOCKEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$TEST_LANE_ROOT/systemctl.log"
case "$*" in
  *is-enabled*) printf '%s\n' "$M746_ENABLED" ;;
  *ActiveState*NRestarts*|*NRestarts*ActiveState*) printf 'ActiveState=%s\nNRestarts=%s\n' "$M746_STATE" "$M746_NRESTARTS" ;;
  *ActiveState*) printf 'ActiveState=%s\n' "$M746_STATE" ;;
  *restart*) printf 'RESTART-CALLED\n' >> "$TEST_LANE_ROOT/systemctl.log" ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-m746/systemctl"
# restart_web_unit probes the lane web URL; answer ok from the mock curl.
cat > "$SANDBOX/mock-m746/curl" <<'MOCKEOF'
#!/usr/bin/env bash
printf 'ok'
MOCKEOF
chmod +x "$SANDBOX/mock-m746/curl"
export PATH="$SANDBOX/mock-m746:$PATH"
export TEST_LANE_ROOT="$SANDBOX/lane-m746" M746_ENABLED=disabled M746_STATE=active M746_NRESTARTS=0
mkdir -p "$TEST_LANE_ROOT"
# web_unit_enabled: only exactly `enabled` passes.
M746_ENABLED=enabled
web_unit_enabled dsh-z.service
M746_ENABLED=disabled
! web_unit_enabled dsh-z.service
M746_ENABLED=masked
! web_unit_enabled dsh-z.service
# restart_web_unit with a disabled unit: no restart call, exit 2 (skip).
M746_ENABLED=disabled
: > "$TEST_LANE_ROOT/systemctl.log"
export DSH_Z_WEB_UNIT=dsh-z.service DSH_Z_WEB_SETTLE_SECONDS=0
rc=0; restart_web_unit dsh-z.service "plugin update" || rc=$?
test "$rc" = 2
! grep -q RESTART-CALLED "$TEST_LANE_ROOT/systemctl.log"
# Enabled and stable: restarts once and succeeds.
M746_ENABLED=enabled M746_STATE=active M746_NRESTARTS=3
: > "$TEST_LANE_ROOT/systemctl.log"
restart_web_unit dsh-z.service "plugin update"
grep -q RESTART-CALLED "$TEST_LANE_ROOT/systemctl.log"
# Crash loop: restart count moves during the settle window -> failure.
M746_ENABLED=enabled M746_STATE=active M746_NRESTARTS=7
: > "$TEST_LANE_ROOT/systemctl.log"
cat > "$SANDBOX/mock-m746/show-count" <<'MOCKEOF'
0
MOCKEOF
cat > "$SANDBOX/mock-m746/systemctl" <<'MOCKEOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$TEST_LANE_ROOT/systemctl.log"
case "$*" in
  *is-enabled*) printf '%s\n' "$M746_ENABLED" ;;
  *ActiveState*)
    n="$(cat "$(dirname "$0")/show-count")"
    printf 'ActiveState=%s\nNRestarts=%s\n' "$M746_STATE" "$((M746_NRESTARTS + n))"
    printf '%s' "$((n + 1))" > "$(dirname "$0")/show-count"
    ;;
  *restart*) printf 'RESTART-CALLED\n' >> "$TEST_LANE_ROOT/systemctl.log" ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-m746/systemctl"
rc=0; restart_web_unit dsh-z.service "plugin update" > "$SANDBOX/m746-crash.log" 2>&1 || rc=$?
test "$rc" -ne 0
grep -q RESTART-CALLED "$TEST_LANE_ROOT/systemctl.log"
grep -q 'crash-looping' "$SANDBOX/m746-crash.log"
# M-746: assert_health with a disabled web unit verifies the backend only and
# passes without probing the (down-by-choice) web.
M746_ENABLED=disabled
export MULTICA_BE_Z_PORT=3180 DRILL_FAIL_HEALTH=0 DSH_Z_WEB_UNIT=dsh-z.service
cat > "$SANDBOX/mock-m746/curl" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
url="${*: -1}"
printf '%s\n' "$url" >> "$TEST_LANE_ROOT/curl.log"
case "$url" in
  *"/healthz") printf '{"status":"ok"}\n' ;;
  *) printf 'curl: (22) 404 %s\n' "$url" >&2; exit 22 ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-m746/curl"
export PATH="$SANDBOX/mock-m746:$PATH"
sed -n '/^assert_health() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/assert-health-m746.sh"
sed -n '/^remote_dsh_z_enabled() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh" >> "$SANDBOX/assert-health-m746.sh"
# shellcheck source=/dev/null
source "$SANDBOX/assert-health-m746.sh"
rm -f "$TEST_LANE_ROOT/curl.log" "$SANDBOX/m746-health.log"
assert_health "$CURRENT_SHA" > "$SANDBOX/m746-health.log" 2>&1
grep -q 'skipping web health probes' "$SANDBOX/m746-health.log"
grep -q '/healthz' "$TEST_LANE_ROOT/curl.log"
! grep -q 'multica/healthz' "$TEST_LANE_ROOT/curl.log"
export PATH="$SANDBOX/mock-bin:$PATH"

# M-1381: remote Incus container plugin sync and served-SHA verification.
# Proves: (a) updated bundle streams via ssh+incus, restarts the container's
# dsh-z.service, verifies served client.js matches the target SHA prefix, and
# writes an "updated" note; (b) when the served bundle stays on an old SHA, the
# tick FAILS (non-zero) and never records "updated"; (c) when the container's
# unit is disabled, the tick FAILS instead of skipping restart; (d) when the
# container bundle hash matches but served JS is stale, it restarts and re-checks.
new_lane m1381-remote
mkdir -p "$SANDBOX/mock-m1381" "$TEST_LANE_ROOT/artifacts/$TARGET_SHA/dsh-plugin/lib" "$TEST_LANE_ROOT/data"
printf 'version=0.17.4-%s-27JAN02-0000\n' "${TARGET_SHA:0:9}" > "$TEST_LANE_ROOT/artifacts/$TARGET_SHA/dsh-plugin/lib/client.js"
cat > "$SANDBOX/mock-m1381/ssh" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$TEST_LANE_ROOT/ssh.log"
case "$*" in
  *"sha256sum"*) printf '%s\n' "${M1381_REMOTE_HASH:-oldhash}" ;;
  *"is-enabled"*) printf '%s\n' "${M1381_REMOTE_ENABLED:-enabled}" ;;
  *"restart"*) printf 'RESTART-REMOTE\n' >> "$TEST_LANE_ROOT/ssh.log" ;;
  *"ActiveState"*) printf '%s\n' "${M1381_REMOTE_STATE:-active}" ;;
  *"tar"*"-xf"*) cat > "$TEST_LANE_ROOT/remote-bundle.tar"; printf 'TAR-COPIED\n' >> "$TEST_LANE_ROOT/ssh.log" ;;
  *) exit 0 ;;
esac
MOCKEOF
cat > "$SANDBOX/mock-m1381/curl" <<'MOCKEOF'
#!/usr/bin/env bash
set -euo pipefail
for a in "$@"; do
  case "$a" in "Idempotency-Key: "*) printf '%s\n' "$a" >> "$TEST_LANE_ROOT/webhook.log"; exit 0 ;; esac
done
url="${*: -1}"
case "$url" in
  *"/plugins/??@multica/dsh-plugin/client.js&rev="*)
    # Multi-MB response to catch SIGPIPE under `set -o pipefail` (M-1381 review).
    printf '0.17.4-%s-27JAN02-0000\n' "${M1381_SERVED_SHA}"
    head -c 3145728 /dev/zero | tr '\0' 'x'
    printf '\n'
    ;;
  *"/")
    printf '<script src="plugins/??@multica/dsh-plugin/client.js&amp;rev=abc123"></script>\n'
    ;;
  *"/multica/healthz") printf '{"status":"ok"}\n' ;;
  *"/multica/health") printf '{"commit":"%s"}\n' "${M1381_SERVED_SHA}" ;;
  *) exit 22 ;;
esac
MOCKEOF
chmod +x "$SANDBOX/mock-m1381/ssh" "$SANDBOX/mock-m1381/curl"
export PATH="$SANDBOX/mock-m1381:$SANDBOX/mock-bin:$PATH"
# Source just the M-1381 helpers + apply_plugin_bundle from autodeploy.sh.
{
  sed -n '/^bundle_hash() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^remote_dsh_z_enabled() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^remote_dsh_z_exec() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^remote_dsh_z_user_systemctl() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^remote_bundle_hash() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^sync_plugin_bundle_remote() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^wait_http_host() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^assert_served_plugin_sha() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^restart_remote_web_unit() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
  sed -n '/^apply_plugin_bundle() {/,/^}/p' "$SANDBOX/bin/autodeploy.sh"
} > "$SANDBOX/m1381-funcs.sh"
log() { printf '%s\n' "$*"; }
source "$SANDBOX/m1381-funcs.sh"
export LANE_ROOT="$TEST_LANE_ROOT" ART="$TEST_LANE_ROOT/artifacts/$TARGET_SHA"
export DSH_Z_PLUGIN_BUNDLE=/mnt/workspace/clouds/dsh-z/bundles/multica-dsh-plugin
export DSH_Z_WEB_UNIT=dsh-z.service
export DSH_Z_REMOTE_HOST=cachyos-server-01 DSH_Z_REMOTE_CONTAINER=dsh-z DSH_Z_REMOTE_USER=ddv
export DSH_Z_SERVED_URL=http://127.0.0.1:3182 DSH_Z_SERVED_HOST_HEADER=dsh-z.ddvnguyen.com
export PLUGIN_PRESENT=1 PLUGIN_SOURCE_SHA="$TARGET_SHA"

# (a) Happy path: hash differs -> copies tar, restarts container, verifies served SHA.
: > "$TEST_LANE_ROOT/ssh.log"
export M1381_REMOTE_HASH=oldhash M1381_REMOTE_ENABLED=enabled M1381_REMOTE_STATE=active M1381_SERVED_SHA="$TARGET_SHA"
apply_plugin_bundle "$TARGET_SHA" > "$SANDBOX/m1381-ok.log" 2>&1
grep -q 'TAR-COPIED' "$TEST_LANE_ROOT/ssh.log"
grep -q 'RESTART-REMOTE' "$TEST_LANE_ROOT/ssh.log"
grep -q 'served plugin verified' "$SANDBOX/m1381-ok.log"
grep -q "^updated from $TARGET_SHA" "$TEST_LANE_ROOT/data/autodeploy-plugin.note"
test -s "$TEST_LANE_ROOT/remote-bundle.tar"

# (b) Served SHA mismatch after copy+restart -> MUST fail and not say "updated".
: > "$TEST_LANE_ROOT/ssh.log"
export M1381_REMOTE_HASH=oldhash M1381_SERVED_SHA=deadbeefdeadbeefdeadbeefdeadbeefdeadbeef
set +e
# Override sleep to avoid waiting 45s in the test loop.
sleep() { SECONDS=$((SECONDS + 45)); }
apply_plugin_bundle "$TARGET_SHA" > "$SANDBOX/m1381-stale.log" 2>&1
rc=$?
unset -f sleep
set -e
test "$rc" -ne 0
grep -q 'served plugin check failed' "$SANDBOX/m1381-stale.log"
! grep -q '^updated' "$TEST_LANE_ROOT/data/autodeploy-plugin.note"

# (c) Remote unit disabled -> MUST fail instead of writing "updated (... skipped)".
: > "$TEST_LANE_ROOT/ssh.log"
export M1381_REMOTE_HASH=oldhash M1381_REMOTE_ENABLED=disabled M1381_SERVED_SHA="$TARGET_SHA"
set +e
apply_plugin_bundle "$TARGET_SHA" > "$SANDBOX/m1381-disabled.log" 2>&1
rc=$?
set -e
test "$rc" -ne 0
grep -q 'is not enabled' "$SANDBOX/m1381-disabled.log"
! grep -q '^updated' "$TEST_LANE_ROOT/data/autodeploy-plugin.note"

# (d) Matching hash in container and verified served JS -> no copy, no restart.
: > "$TEST_LANE_ROOT/ssh.log"
NEW_HASH="$(bundle_hash "$ART/dsh-plugin")"
export M1381_REMOTE_HASH="$NEW_HASH" M1381_REMOTE_ENABLED=enabled M1381_REMOTE_STATE=active M1381_SERVED_SHA="$TARGET_SHA"
apply_plugin_bundle "$TARGET_SHA" > "$SANDBOX/m1381-unchanged.log" 2>&1
! grep -q 'TAR-COPIED' "$TEST_LANE_ROOT/ssh.log"
! grep -q 'RESTART-REMOTE' "$TEST_LANE_ROOT/ssh.log"
grep -q '^unchanged' "$TEST_LANE_ROOT/data/autodeploy-plugin.note"

# (e) Locale-independent bundle hash: C and en_US.UTF-8 must match on mixed case.
LOCALE_DIR="$SANDBOX/locale-bundle"
mkdir -p "$LOCALE_DIR"
printf 'A' > "$LOCALE_DIR/A.js"
printf 'a' > "$LOCALE_DIR/a.js"
printf 'b1' > "$LOCALE_DIR/b-1.js"
printf 'b2' > "$LOCALE_DIR/b_1.js"
HASH_C="$(LC_ALL=C bundle_hash "$LOCALE_DIR")"
HASH_UTF8="$(LC_ALL=en_US.UTF-8 bundle_hash "$LOCALE_DIR")"
test "$HASH_C" = "$HASH_UTF8"

# (f) Unreachable server-01 during full deploy MUST NOT roll back the backend
# or write autodeploy.failed; it keeps autodeploy-plugin.pending and reports
# plugin-red. Then when server-01 comes back, the retry tick reports green.
new_lane m1381-unreachable
# A card and a webhook URL, so both reports are actually posted to the mock.
export TEST_PULLS='[{"title":"fixture (M-1381)"}]'
mkdir -p "$SANDBOX/mock-m1381-down" "$TEST_LANE_ROOT/data"
cat > "$SANDBOX/mock-m1381-down/ssh" <<'MOCKEOF'
#!/usr/bin/env bash
echo "ssh: connect to host cachyos-server-01: Connection timed out" >&2
exit 255
MOCKEOF
chmod +x "$SANDBOX/mock-m1381-down/ssh"
printf 'http://webhook.invalid\n' > "$TEST_LANE_ROOT/webhook"
export PATH="$SANDBOX/mock-m1381-down:$SANDBOX/mock-full:$SANDBOX/mock-bin:$PATH"
export TEST_COMPARE_STATUS=ahead TEST_FAIL_DOWNLOAD=0
export LANE_RUNTIME_ENV="$TEST_LANE_ROOT/runtime.env"
export MULTICA_Z_DEV_CODE=123456 MULTICA_Z_DB_PASSWORD=test MULTICA_Z_PROFILE=z
export LANE_HOME="$TEST_LANE_ROOT/home"
export LANE_ROOT="$TEST_LANE_ROOT" MULTICA_Z_DB_CONTAINER=x MULTICA_Z_DSN_TEMPLATE='postgres://u:PASSWORD@h/db'
export MULTICA_Z_DB_NAME=multica_z AUTODEPLOY_BIN_DIR="$SANDBOX/bin"
export HOME="$SANDBOX/home-full"; mkdir -p "$HOME/.config/systemd/user"
set +e
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/m1381-down.log" 2>&1
rc=$?
set -e
test "$rc" -ne 0
test "$(readlink -f "$TEST_LANE_ROOT/multica-be/current")" = "$TEST_LANE_ROOT/multica-be/releases/$TARGET_SHA"
test ! -e "$TEST_LANE_ROOT/data/autodeploy.failed"
test "$(cat "$TEST_LANE_ROOT/data/autodeploy-plugin.pending")" = "$TARGET_SHA"
grep -q 'FAILED (not rolled back' "$TEST_LANE_ROOT/reports/latest.md"
! grep -q 'rolled back to' "$TEST_LANE_ROOT/reports/latest.md"

# Retry once server-01 recovers: clears pending marker and reports green.
export PATH="$SANDBOX/mock-m1381:$SANDBOX/mock-full:$SANDBOX/mock-bin:$PATH"
export M1381_REMOTE_HASH=oldhash M1381_REMOTE_ENABLED=enabled M1381_REMOTE_STATE=active M1381_SERVED_SHA="$TARGET_SHA"
"$SANDBOX/bin/autodeploy.sh" > "$SANDBOX/m1381-retry.log" 2>&1
test ! -e "$TEST_LANE_ROOT/data/autodeploy-plugin.pending"
grep -q "lane z is on \`${TARGET_SHA:0:9}\`" "$TEST_LANE_ROOT/reports/latest.md"
# The webhook dedupes on the key: recovery must not reuse the plugin-red one.
grep -q -- '-plugin-red$' "$TEST_LANE_ROOT/webhook.log"
test "$(sort -u "$TEST_LANE_ROOT/webhook.log" | wc -l)" -eq 2
unset TEST_PULLS

export PATH="$SANDBOX/mock-bin:$PATH"

printf 'autodeploy safety tests passed\n'
