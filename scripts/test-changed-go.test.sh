#!/usr/bin/env bash
# Tests for scripts/test-changed-go.sh with stubbed git/go (M-892).
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
TEST_DIR=$(mktemp -d "${TMPDIR:-/tmp}/multica-test-changed-go.XXXXXX")
BIN_DIR="$TEST_DIR/bin"
REPO="$TEST_DIR/repo"

cleanup() {
  rm -rf "$TEST_DIR"
}
trap cleanup EXIT

mkdir -p "$BIN_DIR" "$REPO/server/internal/handler" "$REPO/server/pkg/redact"
export PATH="$BIN_DIR:$PATH"
export DATABASE_URL="postgres://scratch/scratch?sslmode=disable"

# Canned outputs controlled per case through files.
echo "merge-base-sha" > "$TEST_DIR/merge-base"
: > "$TEST_DIR/diff-names"
: > "$TEST_DIR/go-test-output"
echo 0 > "$TEST_DIR/go-test-status"

cat >"$BIN_DIR/git" <<'FAKE'
#!/usr/bin/env bash
set -eu
case "${1:-}" in
  rev-parse) exit 0 ;;
  merge-base) cat "$TEST_CASE_DIR/merge-base" ;;
  diff) cat "$TEST_CASE_DIR/diff-names" ;;
  *) echo "unexpected git call: $*" >&2; exit 2 ;;
esac
FAKE

cat >"$BIN_DIR/go" <<'FAKE'
#!/usr/bin/env bash
set -eu
if [ "${1:-}" = "run" ]; then
  echo "migrate up ok"
  exit 0
fi
cat "$TEST_CASE_DIR/go-test-output"
exit "$(cat "$TEST_CASE_DIR/go-test-status")"
FAKE
chmod 755 "$BIN_DIR/git" "$BIN_DIR/go"
export TEST_CASE_DIR="$TEST_DIR"

run_gate() {
  (cd "$REPO" && bash "$SCRIPT_DIR/test-changed-go.sh" --base origin/multica-moct "$@" 2>&1)
}

# Case 1: a SKIP fails the gate even when go test exits 0.
printf '%s\n' server/internal/handler/github.go > "$TEST_DIR/diff-names"
printf '%s\n' '=== RUN   TestLink' '--- SKIP: TestLink (0.00s)' 'ok  example.com/server/internal/handler 0.1s' > "$TEST_DIR/go-test-output"
echo 0 > "$TEST_DIR/go-test-status"
out=$(run_gate || true)
case "$out" in
  *"skipped test"*) ;;
  *) echo "case skip: expected SKIP failure, got:" >&2; printf '%s\n' "$out" >&2; exit 1 ;;
esac
if run_gate >/dev/null 2>&1; then
  echo "case skip: expected non-zero exit" >&2
  exit 1
fi

# Case 2: green run with no skips passes.
printf '%s\n' '=== RUN   TestLink' '--- PASS: TestLink (0.00s)' 'PASS' 'ok  example.com/server/internal/handler 0.1s' > "$TEST_DIR/go-test-output"
out=$(run_gate)
case "$out" in
  *"PASS: changed packages tested"*) ;;
  *) echo "case pass: unexpected output:" >&2; printf '%s\n' "$out" >&2; exit 1 ;;
esac

# Case 3: failing go test fails the gate.
echo 1 > "$TEST_DIR/go-test-status"
printf '%s\n' '--- FAIL: TestLink (0.00s)' 'FAIL' > "$TEST_DIR/go-test-output"
if run_gate >/dev/null 2>&1; then
  echo "case fail: expected non-zero exit" >&2
  exit 1
fi
echo 0 > "$TEST_DIR/go-test-status"

# Case 4: no Go changes exits 0 without running go test.
: > "$TEST_DIR/diff-names"
out=$(run_gate)
case "$out" in
  *"no Go changes"*) ;;
  *) echo "case empty: unexpected output:" >&2; printf '%s\n' "$out" >&2; exit 1 ;;
esac

# Case 5: --require-tests fails a package with no test files.
printf '%s\n' server/pkg/redact/redact.go > "$TEST_DIR/diff-names"
printf '%s\n' '?   example.com/server/pkg/redact [no test files]' > "$TEST_DIR/go-test-output"
if run_gate --require-tests >/dev/null 2>&1; then
  echo "case require-tests: expected non-zero exit" >&2
  exit 1
fi
out=$(run_gate)
case "$out" in
  *"no test files"*) ;;
  *) echo "case warn: expected no-test-files warning, got:" >&2; printf '%s\n' "$out" >&2; exit 1 ;;
esac

echo "test-changed-go.test.sh: all cases passed."
