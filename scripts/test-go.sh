#!/usr/bin/env bash
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
GUARD_SCRIPT="$SCRIPT_DIR/go-test-with-agent-cli-guard.sh"

usage() {
  echo "usage: $0 [--race] [--only regular|handler|migrate|agent|db|pkg]" >&2
}

# The regular group runs ordinary packages, the migrate group runs migration
# tests with bounded parallelism, and the agent group runs with its own limits.
# `--only` selects one group for CI, where internal/handler (the slowest
# package) also gets a group of its own so it can run on a separate runner.
# The default runs everything for local and release checks, with
# internal/handler in the regular group. The fork's db/pkg lanes slice the
# regular group by tree (db: cmd/, internal/ and the module root; pkg:
# server/pkg/** except pkg/agent) so each can run on its own runner; both
# exclude internal/handler and cmd/migrate, which have their own groups.
go_test_args=(test)
only=all
race=false
while [ "$#" -gt 0 ]; do
  case "$1" in
    --race)
      go_test_args+=(-race)
      race=true
      shift
      ;;
    --only)
      case "${2:-}" in
        regular|handler|migrate|agent|db|pkg) only=$2 ;;
        *)
          usage
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      usage
      exit 2
      ;;
  esac
done

# A -race binary sleeps atexit_sleep_ms (1s by default) on every clean exit:
# each package's test binary, and every helper process a test re-executes
# from it, which inherits the race runtime. cmd/multica alone spends minutes
# there. Append rather than replace so a caller's GORACE options still apply.
if [ "$race" = true ]; then
  export GORACE="${GORACE:+$GORACE }atexit_sleep_ms=0"
fi

cd "$REPO_ROOT/server"

if [ "$only" = all ] || [ "$only" = regular ] || [ "$only" = db ] || [ "$only" = pkg ]; then
  packages=$(go list ./...)
  selected=()
  for package in $packages; do
    # pkg/agent always runs in its own throttled invocation, and cmd/migrate
    # has its own group below.
    case "$package" in
      */cmd/migrate|*/pkg/agent|*/pkg/agent/*) continue ;;
    esac
    # internal/handler has its own runner-backed group; only the default
    # all-packages run includes it here.
    case "$only" in
      regular|db)
        case "$package" in */internal/handler) continue ;; esac
        ;;
    esac
    case "$only" in
      db)
        # Everything outside pkg/: cmd/, internal/, module root.
        case "$package" in */pkg/*) continue ;; esac
        ;;
      pkg)
        case "$package" in */pkg/*) ;; *) continue ;; esac
        ;;
    esac
    selected+=("$package")
  done
  if [ "${#selected[@]}" -eq 0 ]; then
    echo "test-go.sh --only $only selected no packages" >&2
    exit 2
  fi
  "$GUARD_SCRIPT" -- go "${go_test_args[@]}" "${selected[@]}"
fi

if [ "$only" = handler ]; then
  "$GUARD_SCRIPT" -- go "${go_test_args[@]}" ./internal/handler
fi

if [ "$only" = all ] || [ "$only" = migrate ]; then
  # Parallel migration fixtures each hold admin and schema pools, and index
  # cleanup hooks open additional connections. Keep them within the shared
  # Postgres budget without reducing the explicit concurrent-runner tests.
  "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -parallel 2 ./cmd/migrate
fi

if [ "$only" = all ] || [ "$only" = agent ]; then
  # Subprocess-backed agent tests have hard deadlines. Limit both package and
  # within-package parallelism so race builds do not starve their parent loops.
  "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -p 2 -parallel 2 ./pkg/agent/...
fi
