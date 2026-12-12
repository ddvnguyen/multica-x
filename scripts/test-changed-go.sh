#!/usr/bin/env bash
# Pre-handoff gate (M-892): run the Go tests for the packages this branch
# changed, against a freshly migrated scratch database, and fail when any
# test skips instead of running.
#
# Why this exists: M-887's PR failed CI on a test that never ran locally
# because the author's database lacked a column (custom_args). A skipped or
# unexecuted test is not a passing test, so the gate migrates first and then
# treats every `--- SKIP` line as a failure.
#
# Usage:
#   DATABASE_URL=postgres://.../... scripts/test-changed-go.sh [--base <ref>] [--require-tests]
#
# Point DATABASE_URL at a scratch database: the script runs `migrate up`
# against it. With no Go changes under server/ it exits 0. Packages with no
# test files only warn unless --require-tests is given.
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)

BASE=""
REQUIRE_TESTS=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    --base)
      BASE="${2:-}"
      shift 2
      ;;
    --require-tests)
      REQUIRE_TESTS=1
      shift
      ;;
    -h|--help)
      sed -n '2,20p' "$0"
      exit 0
      ;;
    *)
      echo "usage: $0 [--base <ref>] [--require-tests]" >&2
      exit 2
      ;;
  esac
done

if [ -z "${DATABASE_URL:-}" ]; then
  echo "test-changed-go.sh: DATABASE_URL is not set; point it at a scratch database." >&2
  exit 2
fi

cd "$REPO_ROOT"

if [ -z "$BASE" ]; then
  if git rev-parse --verify --quiet origin/multica-moct >/dev/null; then
    BASE="origin/multica-moct"
  else
    BASE="origin/main"
  fi
fi
MERGE_BASE="$(git merge-base HEAD "$BASE")"

mapfile -t changed < <(git diff --name-only "$MERGE_BASE"...HEAD -- server/ | grep '\.go$' || true)
if [ "${#changed[@]}" -eq 0 ]; then
  echo "test-changed-go.sh: no Go changes under server/; nothing to run."
  exit 0
fi

declare -A pkgs=()
for f in "${changed[@]}"; do
  dir="$(dirname "$f")"
  if [ -d "$REPO_ROOT/$dir" ]; then
    pkgs["./${dir#server/}"]=1
  fi
done
if [ "${#pkgs[@]}" -eq 0 ]; then
  echo "test-changed-go.sh: changed Go files left no existing package dirs; nothing to run."
  exit 0
fi

echo "test-changed-go.sh: migrating scratch database..."
(cd "$REPO_ROOT/server" && go run ./cmd/migrate up)

echo "test-changed-go.sh: testing ${#pkgs[@]} package(s): ${!pkgs[*]}"
OUT="$(mktemp "${TMPDIR:-/tmp}/test-changed-go.XXXXXX")"
trap 'rm -f "$OUT"' EXIT
TEST_STATUS=0
(cd "$REPO_ROOT/server" && go test -v -count=1 "${!pkgs[@]}" >"$OUT" 2>&1) || TEST_STATUS=$?
cat "$OUT"

SKIPS="$(grep -E '^ *--- SKIP' "$OUT" || true)"
if [ -n "$SKIPS" ]; then
  SKIP_COUNT="$(printf '%s\n' "$SKIPS" | wc -l)"
  echo "test-changed-go.sh: FAIL: $SKIP_COUNT skipped test(s); a skipped test is not a passing test:" >&2
  printf '%s\n' "$SKIPS" >&2
  exit 1
fi

NO_TEST_PKGS="$(grep -E 'no test files' "$OUT" || true)"
if [ -n "$NO_TEST_PKGS" ]; then
  if [ "$REQUIRE_TESTS" -eq 1 ]; then
    echo "test-changed-go.sh: FAIL: --require-tests and these packages have no test files:" >&2
    printf '%s\n' "$NO_TEST_PKGS" >&2
    exit 1
  fi
  echo "test-changed-go.sh: warning: packages with no test files:" >&2
  printf '%s\n' "$NO_TEST_PKGS" >&2
fi

if [ "$TEST_STATUS" -ne 0 ]; then
  echo "test-changed-go.sh: FAIL: go test exited $TEST_STATUS." >&2
  exit 1
fi
echo "test-changed-go.sh: PASS: changed packages tested, no skips."
