#!/usr/bin/env bash
# Deploy an already built release to the Multica containers on server-01.
# Runs on the build host (server-00), where podman holds the images.
#   deploy-server01.sh <image_tag> <commit> [--dry-run]
# The database is backed up first and is never restored automatically.
set -euo pipefail

TAG=${1:?usage: deploy-server01.sh <image_tag> <commit> [--dry-run]}
COMMIT=${2:?missing expected commit}
DRY_RUN=0; [ "${3:-}" = --dry-run ] && DRY_RUN=1
[[ "$TAG" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]] || { echo "invalid image tag" >&2; exit 1; }
HOST=${MULTICA_DEPLOY_HOST:-cachyos-server-01}
API=${MULTICA_DEPLOY_API:-http://100.108.233.103:3702}
WEB=${MULTICA_DEPLOY_WEB:-http://100.108.233.103:3701}
BACKEND_REPO=${MULTICA_BACKEND_IMAGE:-localhost/multica-backend}
WEB_REPO=${MULTICA_WEB_IMAGE:-localhost/multica-web}
WORK=${MULTICA_DEPLOY_WORK:-/mnt/workspace/tmp/multica-server01-deploy}
SSH=(ssh -o BatchMode=yes "$HOST")
log() { echo "[deploy-server01] $*"; }
die() { log "ERROR: $*" >&2; exit 1; }

# One deploy at a time, whether GitHub or Komodo started it.
exec 9>"${MULTICA_DEPLOY_LOCK:-/mnt/workspace/multica-server01-deploy.lock}"
flock -n 9 || die "another deploy is running"

for image in "$BACKEND_REPO:$TAG" "$WEB_REPO:$TAG"; do
  [ "$(podman image inspect --format '{{index .Labels "org.opencontainers.image.revision"}}' "$image")" = "$COMMIT" ] \
    || die "$image is missing or not built from $COMMIT"
done
"${SSH[@]}" 'for i in app-live web-live data; do incus info "$i" >/dev/null || exit 1; done' \
  || die "server-01 instances are not reachable"
# A rebuild wipes app-live's root disk. Refuse (also in a dry run) unless the
# running backend keeps uploads in S3 or on an attached disk.
"${SSH[@]}" 'incus exec app-live -- sh -s' <<'REMOTE' || die "cannot show that uploads survive a rebuild of app-live; nothing changed"
for p in /proc/[0-9]*; do
  env=$(tr '\0' '\n' 2>/dev/null < "$p/environ") || continue
  echo "$env" | grep -q '^DATABASE_URL=' || continue
  echo "$env" | grep -q '^S3_BUCKET=.' && exit 0
  dir=$(echo "$env" | sed -n 's/^LOCAL_UPLOAD_DIR=//p')
  dir=$(cd "$p/cwd" && readlink -f "${dir:-./data/uploads}") || exit 1
  echo "uploads directory: $dir" >&2
  awk -v d="$dir/" '$5 != "/" && index(d, $5 "/") == 1 { found = 1 } END { exit !found }' /proc/self/mountinfo
  exit
done
echo "no running backend found" >&2
exit 1
REMOTE
log "plan: import $TAG on $HOST, back up the database, rebuild app-live and web-live, verify; rebuild the previous images on failure"
if [ "$DRY_RUN" = 1 ]; then log "dry run: nothing changed"; exit 0; fi

mkdir -p "$WORK"
trap 'rm -rf -- "$WORK"' EXIT
"${SSH[@]}" 'mkdir -p -m 700 mmx-live/images mmx-live/state mmx-live/backups'

import_image() { # $1 = podman image, $2 = incus alias
  if "${SSH[@]}" "incus image info $2 >/dev/null 2>&1"; then log "$2 already imported"; return; fi
  local cid meta="$WORK/meta"
  cid=$(podman create "$1")
  podman export "$cid" | zstd -q -T0 -f -o "$WORK/$2.rootfs.tar.zst"
  podman rm "$cid" >/dev/null
  mkdir -p "$meta"
  printf 'architecture: x86_64\ncreation_date: %s\nproperties:\n  description: %s\n' "$(date +%s)" "$2" > "$meta/metadata.yaml"
  tar -C "$meta" -czf "$WORK/$2.metadata.tar.gz" metadata.yaml
  scp -q "$WORK/$2.metadata.tar.gz" "$WORK/$2.rootfs.tar.zst" "$HOST:mmx-live/images/"
  "${SSH[@]}" "incus image import mmx-live/images/$2.metadata.tar.gz mmx-live/images/$2.rootfs.tar.zst --alias $2 && rm mmx-live/images/$2.metadata.tar.gz mmx-live/images/$2.rootfs.tar.zst"
}
import_image "$BACKEND_REPO:$TAG" "multica-backend-$TAG"
import_image "$WEB_REPO:$TAG" "multica-web-$TAG"

old_app=$("${SSH[@]}" 'incus config get app-live volatile.base_image')
old_web=$("${SSH[@]}" 'incus config get web-live volatile.base_image')
[ -n "$old_app" ] && [ -n "$old_web" ] || die "cannot tell which images are running; nothing changed"

"${SSH[@]}" "umask 077; incus exec data -- pg_dump -U multica -d multica -Fc > mmx-live/backups/pre-$TAG.dump && test -s mmx-live/backups/pre-$TAG.dump" \
  || die "database backup failed; nothing changed"

# A rebuild wipes the root disk, so the start scripts and secret files are
# kept on server-01 (mode 0600) and put back afterwards.
"${SSH[@]}" 'set -e; umask 077; cd mmx-live/state
for f in mmx-init.sh mmx-keys.sh mmx-human-tokens.json; do incus file pull app-live/$f app-$f.new; test -s app-$f.new; mv app-$f.new app-$f; done
incus file pull web-live/mmx-init.sh web-mmx-init.sh.new; test -s web-mmx-init.sh.new; mv web-mmx-init.sh.new web-mmx-init.sh' \
  || die "could not save container files; nothing changed"

switch_to() { # $1 = backend image, $2 = web image
  "${SSH[@]}" "set -e; cd mmx-live/state
incus stop -f web-live || true; incus stop -f app-live || true
incus rebuild $1 app-live
incus rebuild $2 web-live
incus file push app-mmx-init.sh app-live/mmx-init.sh --mode 0755
incus file push app-mmx-keys.sh app-live/mmx-keys.sh --mode 0600
incus file push app-mmx-human-tokens.json app-live/mmx-human-tokens.json --mode 0600
incus file push web-mmx-init.sh web-live/mmx-init.sh --mode 0755
incus start app-live; incus start web-live"
}

verify() { # $1 = expected commit, or empty to check readiness only
  local ready commit
  for _ in $(seq 90); do
    ready=$(curl -fsS -m 3 "$API/healthz" 2>/dev/null | jq -r '.status + " " + .checks.migrations' || true)
    commit=$(curl -fsS -m 3 "$API/health" 2>/dev/null | jq -r '.commit // empty' || true)
    if [ "$ready" = "ok ok" ] && { [ -z "$1" ] || [ "$commit" = "$1" ]; } \
       && curl -fsSL -m 5 -o /dev/null "$WEB/login"; then return 0; fi
    sleep 2
  done
  return 1
}

# switch_to runs outside `if`/`&&` so that set -e inside the remote shell and
# the exit status are both honoured.
rc=0
switch_to "multica-backend-$TAG" "multica-web-$TAG" || rc=$?
if [ "$rc" != 0 ] || ! verify "$COMMIT"; then
  log "switch failed; rebuilding the previous images (the database is not restored)"
  rc=0; switch_to "$old_app" "$old_web" || rc=$?
  if [ "$rc" != 0 ] || ! verify ""; then die "ROLLBACK FAILED; inspect server-01"; fi
  die "release $TAG was rolled back"
fi
log "server-01 serves $TAG"

if [ "${SKIP_LOCAL_DAEMON_UPDATE:-0}" = 1 ]; then
  log "done. Local daemon update skipped (SKIP_LOCAL_DAEMON_UPDATE=1); run multica-daemon-rollout to update fleet daemons."
  exit 0
fi
cid=$(podman create "$BACKEND_REPO:$TAG")
podman cp "$cid:/app/multica" "$WORK/multica"
podman rm "$cid" >/dev/null
install -m 755 "$WORK/multica" "$HOME/.local/bin/multica.new"
mv "$HOME/.local/bin/multica.new" "$HOME/.local/bin/multica"
if systemctl --user is-active -q multica-daemon.service; then systemctl --user restart multica-daemon.service; fi
log "done. Run multica-daemon-rollout to update fleet daemons."
