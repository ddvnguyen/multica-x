#!/usr/bin/env bash
# Package a versioned Multica VSIX, nothing committed (M-743 slice 4).
#
#   ./scripts/package.sh [--out <file>] [--vsix <path>]
#
# Stamps package.json at package time from apps/web/package.json (UTC+7,
# scripts/stamp-version.mjs), runs `vsce package`, then restores package.json
# — even when vsce fails. The full MMX tag comes from `--vsix` (see below).
#
# The stamped version omits the short SHA (month names do not sort as semver
# prerelease text), so install and rollback always use `--force`. The SHA is
# shown in About and the Output log from the MMX tag instead: pass
# `--vsix <file>` with the build's `mmx-version.mjs --json` payload, e.g.
#   node ../../scripts/mmx-version.mjs --commit "$SHA" --json > ./mmx.json
#   ./scripts/package.sh --vsix ./mmx.json   (keep the file inside the repo
#   workdir, never /tmp or another run's shared path)
# and the tag is embedded into dist/webview/manifest.json for the About row.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PKG="$HERE/.."
OUT=""
VSIX_JSON=""

while [ $# -gt 0 ]; do
  case "$1" in
    --out) OUT="$2"; shift 2 ;;
    --vsix) VSIX_JSON="$2"; shift 2 ;;
    -h|--help)
      echo "usage: package.sh [--out <file>] [--vsix <mmx-json>]" >&2; exit 0 ;;
    *) echo "unknown flag: $1" >&2; exit 2 ;;
  esac
done

ORIG="$(node -e "console.log(JSON.parse(require('fs').readFileSync('$PKG/package.json','utf8')).version)")"
STAMPED="$(node "$HERE/stamp-version.mjs")"
if [ -z "$OUT" ]; then
  OUT="$PKG/multica-vscode-$STAMPED.vsix"
fi

restore() { node "$HERE/stamp-version.mjs" --restore "$ORIG" >/dev/null; }
trap restore EXIT

node "$HERE/stamp-version.mjs" --apply >/dev/null
echo "version: $STAMPED (package.json restored after packaging)"

if [ -n "$VSIX_JSON" ]; then
  MMX_DEFINE="$(cat "$VSIX_JSON")"
else
  MMX_DEFINE="null"
fi
export MMX_DEFINE

pnpm -C "$PKG" build
mkdir -p "$PKG/dist/webview"
if [ -n "$VSIX_JSON" ]; then
  printf '%s' "$MMX_DEFINE" > "$PKG/dist/webview/manifest.json"
  # The stamped SHA must reach the bundle (review on #466): a prefixed or
  # malformed MMX_DEFINE leaves mmxBuild() null and the About row hides.
  # Fail here rather than ship a VSIX that forgot its own commit.
  SHA="$(node -e "console.log(JSON.parse(process.env.MMX_DEFINE).sha)")"
  if grep -rq "$SHA" "$PKG/dist/webview/assets/"; then
    echo "stamp check: $SHA present in dist/webview"
  else
    echo "stamp check FAILED: $SHA not found under dist/webview" >&2
    exit 1
  fi
fi
(cd "$PKG" && pnpm dlx @vscode/vsce package --no-dependencies --out "$OUT")
echo "packaged: $OUT"
