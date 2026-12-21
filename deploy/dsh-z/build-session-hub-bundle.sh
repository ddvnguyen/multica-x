#!/usr/bin/env bash
# deploy/dsh-z/build-session-hub-bundle.sh — package @multica-ai/dsh-session-hub
# for the lane web profile.
#
# The hub is a host-only plugin: unlike the board plugin it has no browser
# bundle and no runtime dependency to vendor. The DSH 0.3.0 packages it talks
# to (`@deepseek-ai/dsh-session*` and `cordis`) are peer dependencies already
# present in the web profile, so a bundle is just the compiled lib/ plus the
# manifest and its Cordis row.
#
# Run once per plugin version from a checkout with the package built:
#   bash deploy/dsh-z/build-session-hub-bundle.sh <checkout-root> [base-version] [out-dir]
# The third argument lets CI stage the `dsh-session-hub-<sha>` artifact without
# touching the lane's live bundle.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SCRIPT_DIR/dsh-z.env"
die() { echo "ERROR: $*" >&2; exit 1; }

SRC="${1:-}"
[ -n "$SRC" ] || die "usage: $0 <multica-x checkout root> [base-version] [out-dir]"
for f in package.json cordis.patch.yml FORK.md README.md; do
  [ -f "$SRC/packages/dsh-session-hub/$f" ] || die "missing packages/dsh-session-hub/$f in $SRC"
done
[ -f "$SRC/packages/dsh-session-hub/lib/index.js" ] \
  || die "packages/dsh-session-hub is not built in $SRC (run: pnpm --filter @multica-ai/dsh-session-hub build)"

OUT="${3:-${DSH_Z_SESSION_HUB_BUNDLE:-}}"
[ -n "$OUT" ] || die "set DSH_Z_SESSION_HUB_BUNDLE in dsh-z.env or pass an output directory"

VER="$(node -p "require('$SRC/packages/dsh-session-hub/package.json').version")"
if [ -n "${2:-}" ]; then VER="$2"; fi
rm -rf "$OUT"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"

cp -a "$SRC/packages/dsh-session-hub/lib" "$OUT/lib"
cp "$SRC/packages/dsh-session-hub/cordis.patch.yml" \
   "$SRC/packages/dsh-session-hub/FORK.md" \
   "$SRC/packages/dsh-session-hub/README.md" \
   "$OUT/"

# Runtime manifest only: workspace devDeps and build tooling are not resolvable
# in the profile (there is no workspace there). Peer deps stay declared so DSH
# can satisfy them from its own installation.
node - "$SRC/packages/dsh-session-hub/package.json" "$OUT/package.json" "$VER" <<'EOF'
const fs = require("node:fs");
const [src, out, ver] = process.argv.slice(2);
const p = JSON.parse(fs.readFileSync(src, "utf8"));
fs.writeFileSync(out, JSON.stringify({
  name: p.name,
  version: `${ver}+lanez`,
  private: p.private,
  description: p.description,
  type: p.type,
  license: p.license,
  main: p.main,
  types: p.types,
  files: p.files,
  exports: p.exports,
  dsh: p.dsh,
  peerDependencies: p.peerDependencies,
  peerDependenciesMeta: p.peerDependenciesMeta,
}, null, 2) + "\n");
EOF

# Load the shipped bundle exactly as the host does. A relative import without
# its extension or a missing named export would otherwise surface as a dead row.
node --input-type=module -e '
  const { pathToFileURL } = await import("node:url");
  const plugin = await import(pathToFileURL(`${process.argv[1]}/lib/index.js`).href);
  if (plugin.name !== "dsh-session-hub" || typeof plugin.apply !== "function") {
    throw new Error("lib/index.js did not export the session hub host plugin");
  }
  if (!Array.isArray(plugin.inject)) {
    throw new Error("lib/index.js did not export inject");
  }
' "$OUT" || die "bundled lib/ does not load as ESM from $OUT"

echo "wrote $OUT (built from $SRC @ $(git -C "$SRC" rev-parse HEAD 2>/dev/null || echo unknown))"
