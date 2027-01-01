#!/usr/bin/env bash
# Komodo entry point for a Multica release to server-01. Runs on the build host
# (server-00): gate the commit, build its images if needed, hand over to
# deploy-server01.sh, then move the `production` tag that lane z follows.
#   komodo-deploy-server01.sh <commit> [dry_run]     dry_run is 1 unless 0
set -euo pipefail

REPO=ddvnguyen/multica-x
log() { echo "[komodo-deploy] $*"; }
die() { log "ERROR: $*" >&2; exit 1; }

SHA=${1:-}
[[ "$SHA" =~ ^[0-9a-f]{40}$ ]] || die "usage: komodo-deploy-server01.sh <40-char commit> [dry_run 1|0]"
case "${2:-1}" in 1|true) DRY=1 ;; 0|false) DRY=0 ;; *) die "dry_run must be 1 or 0" ;; esac

cd "$(dirname "$0")/.."
# A Komodo terminal is not a login session.
export PATH="$HOME/.local/bin:$PATH"
export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
export TMPDIR=${MULTICA_KOMODO_TMPDIR:-/mnt/workspace/tmp/multica-komodo-deploy}
mkdir -p "$TMPDIR"
for tool in git gh jq node podman zstd ssh scp curl flock; do
  command -v "$tool" >/dev/null || die "$tool is not on PATH"
done
exec 8>"$TMPDIR/lock"
flock -n 8 || die "another Komodo deploy is running"

git fetch -q origin multica-moct
git merge-base --is-ancestor "$SHA" origin/multica-moct || die "$SHA is not on multica-moct"
bash scripts/ci-green-run.sh "$REPO" CI multica-moct "$SHA"
TAG=$(node scripts/mmx-version.mjs --commit "$SHA")
# Checked before anything changes, so a release never goes live without its tag.
[ "$(gh api "repos/$REPO" --jq .permissions.push)" = true ] \
  || die "gh on this host cannot move the production tag"

stack_value() { # $1 = key in the stack env file
  sed -n "s/^$1=//p" "$HOME/.local/share/multica/.env" 2>/dev/null | tail -n1 | tr -d "\"'" || true
}
backend=$(stack_value MULTICA_BACKEND_IMAGE)
web=$(stack_value MULTICA_WEB_IMAGE)
export MULTICA_BACKEND_IMAGE=${backend:-localhost/multica-backend}
export MULTICA_WEB_IMAGE=${web:-localhost/multica-web}

if ! podman image exists "$MULTICA_BACKEND_IMAGE:$TAG" || ! podman image exists "$MULTICA_WEB_IMAGE:$TAG"; then
  [ "$DRY" = 0 ] || die "no images for $TAG yet: a dry run builds nothing, so the server-01 checks did not run"
  src="$TMPDIR/src"
  git worktree remove --force "$src" 2>/dev/null || true
  git worktree add -q --detach "$src" "$SHA"
  trap 'git worktree remove --force "$src"' EXIT
  labels=(--label "org.opencontainers.image.revision=$SHA" --label "org.opencontainers.image.version=$TAG")
  podman build -f "$src/Dockerfile" --build-arg VERSION="$TAG" --build-arg COMMIT="$SHA" \
    "${labels[@]}" -t "$MULTICA_BACKEND_IMAGE:$TAG" "$src"
  podman build -f "$src/Dockerfile.web" --build-arg NEXT_PUBLIC_APP_VERSION="$TAG" \
    "${labels[@]}" -t "$MULTICA_WEB_IMAGE:$TAG" "$src"
fi

args=("$TAG" "$SHA")
if [ "$DRY" = 1 ]; then args+=(--dry-run); fi
bash scripts/deploy-server01.sh "${args[@]}"
if [ "$DRY" = 1 ]; then
  log "dry run: would move tag production to $SHA"
  if [ "${SKIP_DAEMON_ROLLOUT:-0}" = 1 ]; then
    log "dry run: daemon rollout skipped (SKIP_DAEMON_ROLLOUT=1)"
  else
    bash scripts/komodo-deploy-daemons.sh "$SHA" "$DRY" all
  fi
  exit 0
fi

gh api --method PATCH "repos/$REPO/git/refs/tags/production" -f sha="$SHA" -F force=true >/dev/null \
  || die "$TAG is live but the production tag did not move; run this again"

if [ "${SKIP_DAEMON_ROLLOUT:-0}" = 1 ]; then
  log "done: $TAG is live and tag production points at $SHA (daemon rollout skipped: SKIP_DAEMON_ROLLOUT=1)"
  exit 0
fi
bash scripts/komodo-deploy-daemons.sh "$SHA" "$DRY" all
node scripts/daemon-parity.mjs --contains "$SHA"
log "done: $TAG is live, tag production points at $SHA, fleet daemons rolled out and parity verified"
