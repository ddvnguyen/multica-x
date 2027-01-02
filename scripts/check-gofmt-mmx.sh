#!/usr/bin/env bash
# Fork-safe gofmt check (M-1364).
#
# Checks `gofmt -l` on:
#   1. All tracked fork-only Go files under server/ (absent from upstream_base
#      in docs/moct-x/fork-diff-baseline.json).
#   2. Any *.go files changed relative to --base (using --diff-filter=ACMR so
#      deleted files do not error).
#
# Untouched upstream Go files are intentionally excluded so this check enforces
# gofmt without forcing diff noise against upstream.
#
# Usage:
#   bash scripts/check-gofmt-mmx.sh [--base <rev>] [--head <rev>]
#                                   [--baseline <path>] [--upstream-base <rev>]
#
# Exit codes: 0 clean, 1 unformatted Go file(s) found, 2 could not run.
set -euo pipefail

baseline="docs/moct-x/fork-diff-baseline.json"
upstream_base=""
base_ref=""
head_ref=""

while [ "$#" -gt 0 ]; do
  case "$1" in
    --base)
      [ "$#" -ge 2 ] || { echo "Missing value for --base" >&2; exit 2; }
      base_ref="$2"
      shift 2
      ;;
    --head)
      [ "$#" -ge 2 ] || { echo "Missing value for --head" >&2; exit 2; }
      head_ref="$2"
      shift 2
      ;;
    --baseline)
      [ "$#" -ge 2 ] || { echo "Missing value for --baseline" >&2; exit 2; }
      baseline="$2"
      shift 2
      ;;
    --upstream-base)
      [ "$#" -ge 2 ] || { echo "Missing value for --upstream-base" >&2; exit 2; }
      upstream_base="$2"
      shift 2
      ;;
    -h|--help)
      sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *)
      echo "Unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

if ! command -v gofmt >/dev/null 2>&1; then
  echo "gofmt not found in PATH" >&2
  exit 2
fi

if ! command -v git >/dev/null 2>&1; then
  echo "git not found in PATH" >&2
  exit 2
fi

read_upstream_base() {
  local path="$1"
  if command -v node >/dev/null 2>&1; then
    node -e 'const fs = require("fs"); const data = JSON.parse(fs.readFileSync(process.argv[1], "utf8")); if (!data.upstream_base) process.exit(1); console.log(data.upstream_base);' "$path"
  elif command -v jq >/dev/null 2>&1; then
    jq -er '.upstream_base' "$path"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c 'import json, sys; v = json.load(open(sys.argv[1], encoding="utf-8")).get("upstream_base", ""); assert v; print(v)' "$path"
  else
    echo "Need node, jq, or python3 to read $path" >&2
    return 2
  fi
}

if [ -z "$upstream_base" ]; then
  if [ ! -f "$baseline" ]; then
    echo "Cannot read baseline file: $baseline" >&2
    exit 2
  fi
  upstream_base="$(read_upstream_base "$baseline")" || {
    echo "Cannot read upstream_base from $baseline" >&2
    exit 2
  }
fi

if ! git rev-parse --verify "${upstream_base}^{commit}" >/dev/null 2>&1; then
  echo "upstream_base commit not available locally: $upstream_base" >&2
  echo "Fetch it with: git fetch --no-tags --depth=1 origin $upstream_base" >&2
  exit 2
fi

if [ -n "$base_ref" ] && ! git rev-parse --verify "${base_ref}^{commit}" >/dev/null 2>&1; then
  echo "--base commit not available locally: $base_ref" >&2
  exit 2
fi

if [ -n "$head_ref" ] && ! git rev-parse --verify "${head_ref}^{commit}" >/dev/null 2>&1; then
  echo "--head commit not available locally: $head_ref" >&2
  exit 2
fi

declare -A upstream_files=()
while IFS= read -r -d '' f; do
  upstream_files["$f"]=1
done < <(git ls-tree -z -r --name-only "$upstream_base" -- server/)

declare -A selected_files=()
fork_only_count=0
while IFS= read -r -d '' f; do
  case "$f" in
    *.go)
      if [ -z "${upstream_files[$f]+x}" ]; then
        if [ -f "$f" ]; then
          selected_files["$f"]=1
          fork_only_count=$((fork_only_count + 1))
        fi
      fi
      ;;
  esac
done < <(git ls-files -z -- server/)

changed_count=0
if [ -n "$base_ref" ]; then
  diff_args=(diff -z --name-only --diff-filter=ACMR "$base_ref")
  if [ -n "$head_ref" ]; then
    diff_args+=("$head_ref")
  fi
  diff_args+=(-- '*.go')
  while IFS= read -r -d '' f; do
    if [ -f "$f" ]; then
      if [ -z "${selected_files[$f]+x}" ]; then
        selected_files["$f"]=1
      fi
      changed_count=$((changed_count + 1))
    fi
  done < <(git "${diff_args[@]}")
fi

if [ "${#selected_files[@]}" -eq 0 ]; then
  echo "gofmt OK (0 files checked)"
  exit 0
fi

mapfile -d '' sorted_files < <(printf '%s\0' "${!selected_files[@]}" | sort -z)

unformatted=""
if ! unformatted="$(printf '%s\0' "${sorted_files[@]}" | xargs -0 gofmt -l)"; then
  echo "gofmt failed to check files" >&2
  exit 2
fi

if [ -n "$unformatted" ]; then
  echo "gofmt check FAILED. Unformatted Go files:" >&2
  printf '%s\n' "$unformatted" >&2
  echo "Run: gofmt -w <file>..." >&2
  exit 1
fi

echo "gofmt OK (${#sorted_files[@]} files checked: ${fork_only_count} fork-only, ${changed_count} changed vs base)"
