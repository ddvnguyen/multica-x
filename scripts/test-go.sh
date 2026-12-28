#!/usr/bin/env bash
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/.." && pwd)
GUARD_SCRIPT="$SCRIPT_DIR/go-test-with-agent-cli-guard.sh"

usage() {
  echo "usage: $0 [--race] [--only regular|handler|migrate|agent|db|pkg] [--packages-file <path>]" >&2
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
# `--packages-file` optionally narrows PR runs to the affected packages computed
# by scripts/go-affected-packages.mjs (or `ALL` to run the full group). Merge
# queue, main pushes, and local runs omit it and execute everything.
go_test_args=(test)
only=all
race=false
packages_file=""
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
    --packages-file)
      if [ -z "${2:-}" ]; then
        usage
        exit 2
      fi
      packages_file=$2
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

# When --packages-file is supplied and does not contain "ALL", load the newline-
# separated allowlist of affected package import paths.
filter_mode=all
allowed_packages=""
if [ -n "$packages_file" ]; then
  if [ ! -f "$packages_file" ]; then
    echo "packages file not found: $packages_file" >&2
    exit 2
  fi
  if ! grep -qx 'ALL' "$packages_file"; then
    filter_mode=subset
    allowed_packages=$(cat "$packages_file")
  fi
fi

package_allowed() {
  [ "$filter_mode" = all ] && return 0
  printf '%s\n' "$allowed_packages" | grep -Fqx "$1"
}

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
    if package_allowed "$package"; then
      selected+=("$package")
    fi
  done
  if [ "${#selected[@]}" -gt 0 ]; then
    "$GUARD_SCRIPT" -- go "${go_test_args[@]}" "${selected[@]}"
  elif [ -n "$packages_file" ]; then
    echo "No affected $only packages for this PR; skipping (full suite runs in Merge Queue)."
  else
    echo "test-go.sh --only $only selected no packages" >&2
    exit 2
  fi
fi

if [ "$only" = handler ]; then
  if package_allowed "github.com/multica-ai/multica/server/internal/handler"; then
    "$GUARD_SCRIPT" -- go "${go_test_args[@]}" ./internal/handler
  else
    # Keep the repo-wide raw-SQL fence check running on every backend PR even
    # when internal/handler itself is unaffected.
    echo "internal/handler unaffected by this PR; running repo-wide SQL fence guard only (full suite runs in Merge Queue)."
    "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -run '^TestWorkspaceScopedTablesHaveNoRawInserts$' ./internal/handler
  fi
fi

if [ "$only" = all ] || [ "$only" = migrate ]; then
  if package_allowed "github.com/multica-ai/multica/server/cmd/migrate"; then
    # Parallel migration fixtures each hold admin and schema pools, and index
    # cleanup hooks open additional connections. Keep them within the shared
    # Postgres budget without reducing the explicit concurrent-runner tests.
    "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -parallel 2 ./cmd/migrate
  else
    echo "cmd/migrate unaffected by this PR; skipping (full suite runs in Merge Queue)."
  fi
fi

if [ "$only" = all ] || [ "$only" = agent ]; then
  if [ "$filter_mode" = all ]; then
    # Subprocess-backed agent tests have hard deadlines. Limit both package and
    # within-package parallelism so race builds do not starve their parent loops.
    "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -p 2 -parallel 2 ./pkg/agent/...
  else
    packages=$(go list ./...)
    agent_packages=()
    for package in $packages; do
      case "$package" in
        */pkg/agent|*/pkg/agent/*)
          if package_allowed "$package"; then
            agent_packages+=("$package")
          fi
          ;;
      esac
    done
    if [ "${#agent_packages[@]}" -gt 0 ]; then
      "$GUARD_SCRIPT" -- go "${go_test_args[@]}" -p 2 -parallel 2 "${agent_packages[@]}"
    else
      echo "pkg/agent/... unaffected by this PR; skipping (full suite runs in Merge Queue)."
    fi
  fi
fi
