#!/usr/bin/env bash
# Komodo Action wrapper for the multica-x main-stack deploy (M-1103 slice 3).
# Mirrors the inputs of .github/workflows/deploy-main.yml:
#
#   komodo-deploy-main.sh <image_tag> <source_ref> <image_source> [dry_run]
#
#   image_tag     immutable image tag (must equal the generated tag for the commit)
#   source_ref    multica-moct | refs/tags/<tag> | <40-hex commit SHA>
#   image_source  build | staged
#   dry_run       true | false (also 1 | 0); defaults to true when omitted so a
#                 misconfigured Action never mutates the production stack
#
# Dry runs never build images and delegate to scripts/deploy-main.sh with
# --dry-run, which validates staged images and prints the plan without touching
# the stack. The host flock / single-flight lock lives inside deploy-main.sh;
# callers must not add an outer flock on the same lock file.
set -euo pipefail

usage() {
  echo "Usage: $0 <image_tag> <source_ref> <image_source> [dry_run]" >&2
}

die() {
  printf '[komodo-deploy-main] ERROR: %s\n' "$*" >&2
  exit 1
}

log() {
  printf '[komodo-deploy-main %s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"
}

if [ "$#" -lt 3 ] || [ "$#" -gt 4 ]; then
  usage
  exit 2
fi

IMAGE_TAG="$1"
SOURCE_REF="$2"
IMAGE_SOURCE="$3"
DRY_RUN_IN="${4:-true}"

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel 2>/dev/null || true)"
[ -n "$REPO_ROOT" ] || REPO_ROOT="$(cd -- "$SCRIPT_DIR/.." && pwd)"
cd "$REPO_ROOT"

case "${DRY_RUN_IN,,}" in
  true|1|yes) DRY_RUN=true ;;
  false|0|no) DRY_RUN=false ;;
  *) die "invalid dry_run '$DRY_RUN_IN' (expected true/false or 1/0)" ;;
esac

[[ "$IMAGE_TAG" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$ ]] || die "invalid image_tag '$IMAGE_TAG'"
[[ "$IMAGE_SOURCE" =~ ^(build|staged)$ ]] || die "invalid image_source '$IMAGE_SOURCE' (expected build or staged)"
if [ "$DRY_RUN" = true ] && [ "$IMAGE_SOURCE" != staged ]; then
  die "dry_run=true requires image_source=staged so it does not build or mutate host images"
fi

resolve_multica_moct() {
  local local_ref="" remote_ref=""
  if git show-ref --verify --quiet refs/heads/multica-moct; then
    local_ref="$(git rev-parse --verify --quiet refs/heads/multica-moct)"
  fi
  if git show-ref --verify --quiet refs/remotes/origin/multica-moct; then
    remote_ref="$(git rev-parse --verify --quiet refs/remotes/origin/multica-moct)"
  fi
  if [ -n "$local_ref" ] && [ -n "$remote_ref" ]; then
    # A local lane branch that is merely behind origin/multica-moct is stale
    # (deploys must ship the fetched lane head); keep local when it is equal
    # to or ahead of the remote ref.
    if [ "$local_ref" != "$remote_ref" ] && git merge-base --is-ancestor "$local_ref" "$remote_ref" 2>/dev/null; then
      printf '%s' "$remote_ref"
    else
      printf '%s' "$local_ref"
    fi
  elif [ -n "$local_ref" ]; then
    printf '%s' "$local_ref"
  elif [ -n "$remote_ref" ]; then
    printf '%s' "$remote_ref"
  else
    return 1
  fi
}

resolve_commit() {
  local ref="$1"
  if [[ "$ref" =~ ^[0-9a-fA-F]{40}$ ]]; then
    git cat-file -e "${ref}^{commit}" 2>/dev/null || return 1
    printf '%s' "$ref"
  elif [ "$ref" = "multica-moct" ]; then
    resolve_multica_moct
  elif [[ "$ref" =~ ^refs/tags/[A-Za-z0-9][A-Za-z0-9._-]*$ ]]; then
    git check-ref-format "$ref" >/dev/null 2>&1 || return 1
    git rev-parse --verify --quiet "${ref}^{commit}"
  else
    return 1
  fi
}

COMMIT="$(resolve_commit "$SOURCE_REF" || true)"
[[ "$COMMIT" =~ ^[0-9a-fA-F]{40}$ ]] || die "source_ref '$SOURCE_REF' could not be resolved (expected multica-moct, refs/tags/<tag>, or a 40-hex commit SHA)"

# M-556: a unified release pins one SHA. A 40-hex release SHA must already sit
# on multica-moct history so a foreign commit can never ship.
if [[ "$SOURCE_REF" =~ ^[0-9a-fA-F]{40}$ ]]; then
  moct_commit="$(resolve_multica_moct || true)"
  if [ -n "$moct_commit" ]; then
    git merge-base --is-ancestor "$SOURCE_REF" "$moct_commit" \
      || die "source_ref SHA $SOURCE_REF is not an ancestor of multica-moct; merge it first"
  fi
fi

STACK_ENV="${HOME}/.local/share/multica/.env"
read_stack_value() { # $1 = key; prints only a simple KEY=value from the stack env
  [ -f "$STACK_ENV" ] || return 0
  awk -F= -v key="$1" '
    $1 == key {
      sub(/^[^=]*=/, "")
      if ((substr($0, 1, 1) == "\047" && substr($0, length($0), 1) == "\047") ||
          (substr($0, 1, 1) == "\042" && substr($0, length($0), 1) == "\042")) {
        $0 = substr($0, 2, length($0) - 2)
      }
      print
      found++
    }
    END {if (found > 1) exit 2}
  ' "$STACK_ENV"
}

BACKEND_REPO="$(read_stack_value MULTICA_BACKEND_IMAGE || true)"
WEB_REPO="$(read_stack_value MULTICA_WEB_IMAGE || true)"
BACKEND_REPO="${BACKEND_REPO:-ghcr.io/multica-ai/multica-backend}"
WEB_REPO="${WEB_REPO:-ghcr.io/multica-ai/multica-web}"
[[ "$BACKEND_REPO" =~ ^[A-Za-z0-9./:_-]+$ ]] || die "invalid backend image repository '$BACKEND_REPO'"
[[ "$WEB_REPO" =~ ^[A-Za-z0-9./:_-]+$ ]] || die "invalid web image repository '$WEB_REPO'"

if [ "$IMAGE_SOURCE" = build ] && [ "$DRY_RUN" = false ]; then
  log "building images $BACKEND_REPO:$IMAGE_TAG and $WEB_REPO:$IMAGE_TAG for $COMMIT"
  podman build -f Dockerfile \
    --build-arg VERSION="$IMAGE_TAG" --build-arg COMMIT="$COMMIT" \
    --label "org.opencontainers.image.revision=$COMMIT" \
    --label "org.opencontainers.image.version=$IMAGE_TAG" \
    -t "$BACKEND_REPO:$IMAGE_TAG" .
  podman build -f Dockerfile.web \
    --build-arg NEXT_PUBLIC_APP_VERSION="$IMAGE_TAG" \
    --label "org.opencontainers.image.revision=$COMMIT" \
    --label "org.opencontainers.image.version=$IMAGE_TAG" \
    -t "$WEB_REPO:$IMAGE_TAG" .
fi

if [ "$IMAGE_SOURCE" = staged ] || [ "$DRY_RUN" = true ]; then
  for image in "$BACKEND_REPO:$IMAGE_TAG" "$WEB_REPO:$IMAGE_TAG"; do
    podman image exists "$image" || die "staged image is missing: $image"
    image_commit="$(podman image inspect --format '{{ index .Labels "org.opencontainers.image.revision" }}' "$image" 2>/dev/null || true)"
    [ "$image_commit" = "$COMMIT" ] || die "image $image has revision label '$image_commit', expected $COMMIT"
    image_tag="$(podman image inspect --format '{{ index .Labels "org.opencontainers.image.version" }}' "$image" 2>/dev/null || true)"
    [ "$image_tag" = "$IMAGE_TAG" ] || die "image $image has version label '$image_tag', expected $IMAGE_TAG"
  done
fi

ARGS=("$IMAGE_TAG" "$COMMIT" 0 --force)
if [ "$DRY_RUN" = true ]; then ARGS+=(--dry-run); fi

log "delegating to scripts/deploy-main.sh (source_ref=$SOURCE_REF commit=$COMMIT image_source=$IMAGE_SOURCE dry_run=$DRY_RUN)"
exec bash scripts/deploy-main.sh "${ARGS[@]}"
