#!/usr/bin/env bash
# Deploy an already built release to the Multica containers on server-01.
# Runs on the build host (server-00), where podman holds the images.
#   deploy-server01.sh <image_tag> <commit> [--dry-run]
# The database is backed up first and is never restored automatically.
# Before the switch both containers are copied (btrfs CoW) to <name>-pre-<time>;
# any failure or interruption puts those copies back. Incus snapshots cannot be
# used here: `incus rebuild` refuses an instance that has any.
# MULTICA_DEPLOY_DRILL=1 fails the new release on purpose to test the rollback.
set -euo pipefail

TAG=${1:?usage: deploy-server01.sh <image_tag> <commit> [--dry-run]}
COMMIT=${2:?missing expected commit}
DRY_RUN=0; [ "${3:-}" = --dry-run ] && DRY_RUN=1
[[ "$TAG" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]] || { echo "invalid image tag" >&2; exit 1; }
HOST=${MULTICA_DEPLOY_HOST:-cachyos-server-01}
API=${MULTICA_DEPLOY_API:-http://100.108.233.103:3702}
WEB=${MULTICA_DEPLOY_WEB:-http://100.108.233.103:3701}
EDGE_HOST=${MULTICA_DEPLOY_EDGE_HOST:-multica.ddvnguyen.com}
EDGE_IP=${MULTICA_DEPLOY_EDGE_IP:-100.108.233.103}
KEEP=${MULTICA_DEPLOY_KEEP:-3}
STAMP=${MULTICA_DEPLOY_STAMP:-$(date +%Y%m%d%H%M%S)}
WEB_INIT="$(cd "$(dirname "$0")" && pwd)/deploy-server01.web-init.sh"
BACKEND_REPO=${MULTICA_BACKEND_IMAGE:-localhost/multica-backend}
WEB_REPO=${MULTICA_WEB_IMAGE:-localhost/multica-web}
WORK=${MULTICA_DEPLOY_WORK:-/mnt/workspace/tmp/multica-server01-deploy}
SSH=(ssh -o BatchMode=yes "$HOST")
log() { echo "[deploy-server01] $*"; }
die() { log "ERROR: $*" >&2; exit 1; }
edge() { curl -fsSL -m 5 --resolve "$EDGE_HOST:443:$EDGE_IP" "https://$EDGE_HOST$1"; }
[ -s "$WEB_INIT" ] || die "$WEB_INIT is missing"

# One deploy at a time, whether GitHub or Komodo started it.
exec 9>"${MULTICA_DEPLOY_LOCK:-/mnt/workspace/multica-server01-deploy.lock}"
flock -n 9 || die "another deploy is running"

for image in "$BACKEND_REPO:$TAG" "$WEB_REPO:$TAG"; do
  [ "$(podman image inspect --format '{{index .Labels "org.opencontainers.image.revision"}}' "$image")" = "$COMMIT" ] \
    || die "$image is missing or not built from $COMMIT"
done
"${SSH[@]}" 'for i in app-live web-live data; do incus info "$i" >/dev/null || exit 1; done' \
  || die "server-01 instances are not reachable"
"${SSH[@]}" 'for i in app-live web-live; do [ -z "$(incus snapshot list "$i" -f csv)" ] || exit 1; done' \
  || die "app-live or web-live has snapshots, which block incus rebuild; delete them first"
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
log "plan: import $TAG on $HOST, back up the database, copy and rebuild app-live and web-live, verify; put the copies back on failure"
if [ "$DRY_RUN" = 1 ]; then log "dry run: nothing changed"; exit 0; fi

mkdir -p "$WORK"
SWITCHING=0
on_exit() {
  local rc=$?
  if [ "$SWITCHING" = 1 ]; then
    SWITCHING=0
    log "switch failed or was interrupted; restoring the pre-deploy copies (the database is not restored)"
    if restore && verify ""; then log "release $TAG was rolled back"
    else log "ERROR: ROLLBACK FAILED; inspect server-01 (copies: app-live-pre-$STAMP web-live-pre-$STAMP)" >&2; fi
    [ "$rc" != 0 ] || rc=1
  fi
  rm -rf -- "$WORK"
  exit "$rc"
}
trap on_exit EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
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

"${SSH[@]}" "umask 077; incus exec data -- pg_dump -U multica -d multica -Fc > mmx-live/backups/pre-$TAG.dump && test -s mmx-live/backups/pre-$TAG.dump" \
  || die "database backup failed; nothing changed"

# A rebuild wipes the root disk, so the start scripts and secret files are
# kept on server-01 (mode 0600) and put back afterwards.
"${SSH[@]}" 'set -e; umask 077; cd mmx-live/state
for f in mmx-init.sh mmx-keys.sh mmx-human-tokens.json; do incus file pull app-live/$f app-$f.new; test -s app-$f.new; mv app-$f.new app-$f; done
' || die "could not save container files; nothing changed"
scp -q "$WEB_INIT" "$HOST:mmx-live/state/web-mmx-init.sh" || die "could not send the web start script; nothing changed"

switch_to() { # $1 = backend image, $2 = web image
  "${SSH[@]}" "set -e; cd mmx-live/state
for i in web-live app-live; do incus stop --timeout 30 \$i || incus stop -f \$i || true; done
incus rebuild $1 app-live
incus rebuild $2 web-live
incus file push app-mmx-init.sh app-live/mmx-init.sh --mode 0755
incus file push app-mmx-keys.sh app-live/mmx-keys.sh --mode 0600
incus file push app-mmx-human-tokens.json app-live/mmx-human-tokens.json --mode 0600
incus file push web-mmx-init.sh web-live/mmx-init.sh --mode 0755
incus start app-live; incus start web-live"
}

# Copies never start by themselves. A copy must also give up its pinned address:
# Incus refuses to start an instance whose address another instance declares.
# The address is kept in user.deploy.ipv4 and restore() puts it back.
backup() {
  "${SSH[@]}" "set -e; for i in app-live web-live; do
c=\$i-pre-$STAMP
incus copy \$i \$c --instance-only
incus config set \$c boot.autostart=false
ip=\$(incus config device get \$i eth0 ipv4.address 2>/dev/null || true)
if [ -n \"\$ip\" ]; then incus config set \$c user.deploy.ipv4=\$ip; incus config device unset \$c eth0 ipv4.address; fi
done"
}

restore() {
  "${SSH[@]}" "set -e
for i in app-live web-live; do incus info \$i-pre-$STAMP >/dev/null; done
for i in web-live app-live; do
  c=\$i-pre-$STAMP
  ip=\$(incus config get \$c user.deploy.ipv4)
  incus stop -f \$i 2>/dev/null || true
  if incus info \$i >/dev/null 2>&1; then incus delete \$i; fi
  # The remote shell is zsh: no \${ip:+...}, it would arrive as one argument.
  if [ -n \"\$ip\" ]; then incus copy \$c \$i --instance-only -d eth0,ipv4.address=\$ip
  else incus copy \$c \$i --instance-only; fi
  incus config set \$i boot.autostart=true
  incus config unset \$i user.deploy.ipv4 2>/dev/null || true
done
incus start app-live; incus start web-live"
}

prune() {
  "${SSH[@]}" "for i in app-live web-live; do
incus list -f csv -c n | grep \"^\$i-pre-\" | sort -r | tail -n +$((KEEP + 1)) | while read -r old; do incus delete \"\$old\" </dev/null; done
done"
}

verify() { # $1 = expected commit, or empty to check readiness only
  local ready commit
  for _ in $(seq 90); do
    ready=$(curl -fsS -m 3 "$API/healthz" 2>/dev/null | jq -r '.status + " " + .checks.migrations' || true)
    commit=$(curl -fsS -m 3 "$API/health" 2>/dev/null | jq -r '.commit // empty' || true)
    if [ "$ready" = "ok ok" ] && { [ -z "$1" ] || [ "$commit" = "$1" ]; } \
       && curl -fsSL -m 5 -o /dev/null "$WEB/login" \
       && { [ "$EDGE_GATE" = 0 ] || { edge /health >/dev/null 2>&1 && edge /login >/dev/null 2>&1; }; }; then return 0; fi
    sleep 2
  done
  return 1
}

# An edge that is already broken must not block the release that may fix it.
EDGE_GATE=1
edge /health >/dev/null 2>&1 || { EDGE_GATE=0; log "WARNING: $EDGE_HOST via $EDGE_IP is unhealthy before the deploy; skipping the edge check"; }

backup || die "could not copy the containers; nothing changed (remove any *-pre-$STAMP instance)"

# From here on_exit() restores the copies unless the release is verified.
SWITCHING=1
switch_to "multica-backend-$TAG" "multica-web-$TAG"
verify "$COMMIT" || die "release $TAG did not become healthy"
[ "${MULTICA_DEPLOY_DRILL:-0}" != 1 ] || die "drill: failing release $TAG on purpose"
SWITCHING=0
log "server-01 serves $TAG"
prune || log "WARNING: could not prune old copies"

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
