#!/usr/bin/env bash
# scripts/containment/manifest.test.sh — sandbox tests for lib.sh's manifest and
# rollback helpers (M-1142). Runs unprivileged in a temporary tree.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=lib.sh
. "$REPO_ROOT/scripts/containment/lib.sh"

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "PASS: $*"; }

# --- test 1: restore never chmods a symlink's target (the M-1142 rollback bug) ---
mkdir -p "$TMP/t1/bin"
printf 'binary' > "$TMP/t1/binary"
chmod 755 "$TMP/t1/binary"
ln -s ../binary "$TMP/t1/bin/multica"
m1="$TMP/t1.manifest"
: > "$m1"
manifest_record_path "$m1" "$TMP/t1/bin/multica"
grep -q $'symbolic link\t'"$TMP/t1/bin/multica"$'\t' "$m1" || fail "symlink not recorded as symbolic link"
grep -q $'\t\.\./binary$' "$m1" || fail "symlink target not recorded"
cat > "$TMP/fake-chmod" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_CHMOD_LOG"
exit 0
EOF
chmod +x "$TMP/fake-chmod"
chmod 777 "$TMP/t1/bin/multica" # what the old rollback did: chmod follows the link
chmod 755 "$TMP/t1/binary"      # reset so restore has nothing to fix
FAKE_CHMOD_LOG="$TMP/chmod.log" MANIFEST_CHMOD="$TMP/fake-chmod" manifest_restore "$m1" || fail "restore failed"
[ "$(stat -c '%a' "$TMP/t1/binary")" = "755" ] || fail "restore changed symlink target mode"
if [ -s "$TMP/chmod.log" ] && grep -Fq "$TMP/t1/bin/multica" "$TMP/chmod.log"; then
  fail "restore ran chmod on a symlink path"
fi
pass "restore skips chmod on symlinks and leaves the target mode intact"

# --- test 2: full tree is recorded and restore fixes dirs/files only ---
mkdir -p "$TMP/t2/shared/nested"
printf 'a' > "$TMP/t2/shared/a.txt"
printf 'b' > "$TMP/t2/shared/nested/b.txt"
ln -s a.txt "$TMP/t2/shared/link"
chmod 755 "$TMP/t2/shared" "$TMP/t2/shared/nested"
chmod 644 "$TMP/t2/shared/a.txt" "$TMP/t2/shared/nested/b.txt"
m2="$TMP/t2.manifest"
: > "$m2"
manifest_record_tree "$m2" "$TMP/t2/shared"
for p in "$TMP/t2/shared" "$TMP/t2/shared/nested" "$TMP/t2/shared/a.txt" \
         "$TMP/t2/shared/nested/b.txt" "$TMP/t2/shared/link"; do
  grep -Fq $'\t'"$p"$'\t' "$m2" || fail "tree manifest missing $p"
done
chmod 700 "$TMP/t2/shared" "$TMP/t2/shared/nested"
chmod 600 "$TMP/t2/shared/a.txt" "$TMP/t2/shared/nested/b.txt"
manifest_restore "$m2" || fail "tree restore failed"
[ "$(stat -c '%a' "$TMP/t2/shared")" = "755" ] || fail "dir mode not restored"
[ "$(stat -c '%a' "$TMP/t2/shared/a.txt")" = "644" ] || fail "file mode not restored"
[ -L "$TMP/t2/shared/link" ] || fail "symlink replaced"
[ "$(readlink "$TMP/t2/shared/link")" = "a.txt" ] || fail "symlink target changed"
pass "tree manifest records every path and restores modes"

# --- test 3: post-apply files created by mmx-* are returned to the original owner ---
mkdir -p "$TMP/t3/shared/pre"
printf 'old' > "$TMP/t3/shared/pre/old.txt"
m3="$TMP/t3.manifest"
: > "$m3"
manifest_record_tree "$m3" "$TMP/t3/shared"
# Files created after apply (owned by the current user in this sandbox; the
# stub records what rollback would chown).
printf 'new' > "$TMP/t3/shared/post.txt"
mkdir -p "$TMP/t3/shared/post-dir"
ln -s post.txt "$TMP/t3/shared/post-link"
: > "$TMP/chown3.log"
cat > "$TMP/fake-chown" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_CHOWN_LOG"
exit 0
EOF
chmod +x "$TMP/fake-chown"
FAKE_CHOWN_LOG="$TMP/chown3.log" MANIFEST_CHOWN="$TMP/fake-chown" \
  manifest_chown_new "$m3" "$TMP/t3/shared" "ddv" "mmx-run" || fail "chown_new failed"
grep -Fq "$TMP/t3/shared/post.txt" "$TMP/chown3.log" || fail "new file not returned to owner"
grep -Fq "ddv:mmx-run" "$TMP/chown3.log" || fail "wrong owner target for new files"
grep -Fq -- "-h ddv:mmx-run -- $TMP/t3/shared/post-link" "$TMP/chown3.log" || fail "new symlink not chowned with -h"
grep -Fq "$TMP/t3/shared/post-dir" "$TMP/chown3.log" || fail "new dir not returned to owner"
if grep -Fq "$TMP/t3/shared/pre/old.txt" "$TMP/chown3.log"; then
  fail "pre-existing file was treated as new"
fi
pass "rollback returns post-apply files and symlinks to the pre-apply owner"

echo "ALL MANIFEST TESTS PASSED"
