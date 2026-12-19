#!/usr/bin/env bash
# scripts/containment/migrate.test.sh — tests for migrate.sh argument handling.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$REPO_ROOT/scripts/containment/migrate.sh"

# usage error on no arg
if bash "$SCRIPT" >/dev/null 2>&1; then
  echo "FAIL: expected usage error with no arg"; exit 1
else
  echo "PASS: usage error with no arg"
fi

# dry-run prints plan and exits 0
out="$(bash "$SCRIPT" --dry-run 2>&1)"
echo "$out" | grep -q "DRY RUN" || { echo "FAIL: dry-run missing header"; exit 1; }
echo "$out" | grep -q "mmx-agent" || { echo "FAIL: dry-run missing agent user"; exit 1; }
echo "PASS: dry-run prints plan"

# apply without root fails
if bash "$SCRIPT" --apply >/dev/null 2>&1; then
  echo "FAIL: apply should require root"; exit 1
else
  echo "PASS: apply requires root"
fi

# rollback without state fails
if bash "$SCRIPT" --rollback >/dev/null 2>&1; then
  echo "FAIL: rollback should require root/state"; exit 1
else
  echo "PASS: rollback requires root/state"
fi

echo "ALL TESTS PASSED"