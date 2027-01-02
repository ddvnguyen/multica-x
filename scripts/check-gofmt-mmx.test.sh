#!/usr/bin/env bash
# Unit tests for scripts/check-gofmt-mmx.sh (M-1364).
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/check-gofmt-mmx.sh"

if [ -n "${TMPDIR:-}" ]; then
  TMP_PARENT="$TMPDIR"
elif [ -d /mnt/workspace/tmp ]; then
  TMP_PARENT="/mnt/workspace/tmp"
else
  TMP_PARENT="/tmp"
fi
mkdir -p "$TMP_PARENT"
TMP_ROOT="$(mktemp -d "$TMP_PARENT/check-gofmt-mmx-test.XXXXXX")"
trap 'rm -rf "$TMP_ROOT"' EXIT

pass_count=0
fail_count=0

pass() {
  pass_count=$((pass_count + 1))
  echo "PASS: $1"
}

fail() {
  fail_count=$((fail_count + 1))
  echo "FAIL: $1" >&2
}

init_fixture_repo() {
  local dir="$1"
  mkdir -p "$dir/server/upstream" "$dir/server/fork" "$dir/docs/moct-x"
  git -C "$dir" init -q
  git -C "$dir" config user.name "Test"
  git -C "$dir" config user.email "test@example.com"

  # Upstream file intentionally unformatted.
  cat >"$dir/server/upstream/untouched.go" <<'EOF'
package upstream
func   Untouched( )  int {
return   1
}
EOF
  # Another upstream file intentionally unformatted (to be deleted in a later test).
  cat >"$dir/server/upstream/todelete.go" <<'EOF'
package upstream
func   ToDelete( ) int {
return 2
}
EOF
  git -C "$dir" add server/upstream/untouched.go server/upstream/todelete.go
  git -C "$dir" commit -qm "upstream base"
  local upstream_sha
  upstream_sha="$(git -C "$dir" rev-parse HEAD)"

  cat >"$dir/docs/moct-x/fork-diff-baseline.json" <<EOF
{
  "upstream_base": "$upstream_sha",
  "modified_files": 0,
  "changed_lines": 0
}
EOF

  # Properly formatted fork-only file.
  cat >"$dir/server/fork/clean.go" <<'EOF'
package fork

func Clean() int {
	return 1
}
EOF
  git -C "$dir" add docs/moct-x/fork-diff-baseline.json server/fork/clean.go
  git -C "$dir" commit -qm "fork baseline"
  echo "$upstream_sha"
}

# Test 1: Clean pass with untouched unformatted upstream file and clean fork-only file.
t1="$TMP_ROOT/t1"
init_fixture_repo "$t1" >/dev/null
if (cd "$t1" && bash "$SCRIPT") >"$TMP_ROOT/t1.out" 2>&1; then
  pass "clean pass ignores untouched unformatted upstream file"
else
  cat "$TMP_ROOT/t1.out" >&2
  fail "clean pass should exit 0"
fi

# Test 2: Unformatted fork-only file fails.
t2="$TMP_ROOT/t2"
init_fixture_repo "$t2" >/dev/null
cat >"$t2/server/fork/bad.go" <<'EOF'
package fork
func   Bad( ) int {
return   2
}
EOF
git -C "$t2" add server/fork/bad.go
if (cd "$t2" && bash "$SCRIPT") >"$TMP_ROOT/t2.out" 2>&1; then
  fail "unformatted fork-only file should fail"
elif grep -q "server/fork/bad.go" "$TMP_ROOT/t2.out"; then
  pass "unformatted fork-only file fails and reports path"
else
  cat "$TMP_ROOT/t2.out" >&2
  fail "unformatted fork-only file failed without reporting path"
fi

# Test 3: Changed unformatted upstream file fails when --base is given.
t3="$TMP_ROOT/t3"
init_fixture_repo "$t3" >/dev/null
base_sha="$(git -C "$t3" rev-parse HEAD)"
cat >"$t3/server/upstream/untouched.go" <<'EOF'
package upstream
func   Untouched( )  int {
return   42
}
EOF
git -C "$t3" add server/upstream/untouched.go
git -C "$t3" commit -qm "modify upstream file"
if (cd "$t3" && bash "$SCRIPT" --base "$base_sha") >"$TMP_ROOT/t3.out" 2>&1; then
  fail "changed unformatted upstream file should fail"
elif grep -q "server/upstream/untouched.go" "$TMP_ROOT/t3.out"; then
  pass "changed unformatted upstream file fails and reports path"
else
  cat "$TMP_ROOT/t3.out" >&2
  fail "changed upstream file failed without reporting path"
fi

# Test 4: Untouched unformatted upstream file is still excluded when --base is given.
t4="$TMP_ROOT/t4"
init_fixture_repo "$t4" >/dev/null
base_sha="$(git -C "$t4" rev-parse HEAD)"
echo "// docs only" >"$t4/README.md"
git -C "$t4" add README.md
git -C "$t4" commit -qm "docs only"
if (cd "$t4" && bash "$SCRIPT" --base "$base_sha") >"$TMP_ROOT/t4.out" 2>&1; then
  pass "untouched upstream file excluded with --base"
else
  cat "$TMP_ROOT/t4.out" >&2
  fail "untouched upstream file should be excluded with --base"
fi

# Test 5: Deleted Go file relative to --base does not error (--diff-filter=ACMR).
t5="$TMP_ROOT/t5"
init_fixture_repo "$t5" >/dev/null
base_sha="$(git -C "$t5" rev-parse HEAD)"
git -C "$t5" rm -q server/upstream/todelete.go
git -C "$t5" commit -qm "delete upstream go file"
if (cd "$t5" && bash "$SCRIPT" --base "$base_sha") >"$TMP_ROOT/t5.out" 2>&1; then
  pass "deleted Go file relative to --base does not error"
else
  cat "$TMP_ROOT/t5.out" >&2
  fail "deleted Go file should not cause an error"
fi

# Test 6: Unresolvable --base ref exits 2.
t6="$TMP_ROOT/t6"
init_fixture_repo "$t6" >/dev/null
rc=0
(cd "$t6" && bash "$SCRIPT" --base "nonexistent-ref-xyz") >"$TMP_ROOT/t6.out" 2>&1 || rc=$?
if [ "$rc" -eq 2 ]; then
  pass "unresolvable --base exits 2"
else
  cat "$TMP_ROOT/t6.out" >&2
  fail "unresolvable --base should exit 2 (got $rc)"
fi

echo "Summary: $pass_count passed, $fail_count failed"
[ "$fail_count" -eq 0 ]
