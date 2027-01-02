#!/usr/bin/env bash
# Fork-owned auto-discovering shell test runner (M-1357).
#
# Runs all shell test suites under scripts/ that are not wired into the
# upstream ci.yml / nightly.yml or mmx-containment.yml workflows, and verifies
# discovery parity across every scripts/**/*.test.sh file so new suites cannot
# silently skip CI. Kept outside upstream workflows to preserve zero new
# upstream diff under the fork-diff ratchet.
#
# Usage:
#   bash scripts/run-mmx-shell-tests.sh
#   bash scripts/run-mmx-shell-tests.sh --check-parity-only
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

CHECK_PARITY_ONLY=0
for arg in "$@"; do
  case "$arg" in
    --check-parity-only) CHECK_PARITY_ONLY=1 ;;
    -h|--help)
      printf 'Usage: %s [--check-parity-only]\n' "$0"
      exit 0
      ;;
    *)
      printf 'Unknown option: %s\n' "$arg" >&2
      exit 2
      ;;
  esac
done

WORKFLOWS=(
  ".github/workflows/ci.yml"
  ".github/workflows/mmx-containment.yml"
  ".github/workflows/mmx-gofmt.yml"
  ".github/workflows/nightly.yml"
)

# Suites owned by this runner (not wired in the workflows above).
UNWIRED_SUITES=(
  "scripts/lane-z/autodeploy-daemon-disabled.test.sh"
  "scripts/lane-z/autodeploy-daemon-refresh.test.sh"
  "scripts/lane-z/autodeploy-mmx-switch.test.sh"
  "scripts/lane-z/autodeploy-safety.test.sh"
  "scripts/lane-z/autodeploy.test.sh"
  "scripts/lane-z/rollback.test.sh"
  "scripts/mmx-migrate/mmx-migrate.test.sh"
  "scripts/multica-daemon-ctl.test.sh"
  "scripts/prune-workspace-tmp.test.sh"
  "scripts/prune-workspaces.test.sh"
)

# Suites invoked transitively by another CI-covered test script.
# Format: "<suite>:<caller>"
TRANSITIVE_SUITES=(
  "scripts/deploy-server01.test.sh:scripts/deploy-main.test.sh"
  "scripts/selfhost-wait.test.sh:scripts/selfhost-config.test.sh"
)

in_unwired() {
  local target="$1" s
  for s in "${UNWIRED_SUITES[@]}"; do
    [[ "$s" == "$target" ]] && return 0
  done
  return 1
}

in_workflow() {
  local target="$1" wf
  for wf in "${WORKFLOWS[@]}"; do
    if [[ -f "$wf" ]] && grep -qF -- "$target" "$wf"; then
      return 0
    fi
  done
  return 1
}

transitive_caller_valid() {
  local target="$1" entry suite caller base
  for entry in "${TRANSITIVE_SUITES[@]}"; do
    suite="${entry%%:*}"
    caller="${entry#*:}"
    if [[ "$suite" == "$target" ]]; then
      base="$(basename "$suite")"
      if [[ ! -f "$caller" ]]; then
        printf '  ERROR: transitive caller missing for %s: %s\n' "$suite" "$caller" >&2
        return 1
      fi
      if ! grep -qF -- "$base" "$caller"; then
        printf '  ERROR: transitive caller %s does not reference %s\n' "$caller" "$base" >&2
        return 1
      fi
      if in_unwired "$caller" || in_workflow "$caller"; then
        return 0
      fi
      printf '  ERROR: transitive caller %s (for %s) is not itself covered in CI or this runner\n' "$caller" "$suite" >&2
      return 1
    fi
  done
  return 1
}

check_discovery_parity() {
  local missing=() stale=() total=0 suite
  while IFS= read -r suite; do
    total=$((total + 1))
    if in_unwired "$suite" || in_workflow "$suite" || transitive_caller_valid "$suite"; then
      continue
    fi
    missing+=("$suite")
  done < <(find scripts -type f -name '*.test.sh' | sort)

  for suite in "${UNWIRED_SUITES[@]}"; do
    if [[ ! -f "$suite" ]]; then
      stale+=("$suite")
    fi
  done

  if (( ${#stale[@]} > 0 )); then
    printf 'Discovery parity FAILED: stale entries in scripts/run-mmx-shell-tests.sh:\n' >&2
    for suite in "${stale[@]}"; do printf '  - %s\n' "$suite" >&2; done
    return 1
  fi

  if (( ${#missing[@]} > 0 )); then
    printf 'Discovery parity FAILED: shell test suites not wired into CI or scripts/run-mmx-shell-tests.sh:\n' >&2
    for suite in "${missing[@]}"; do printf '  - %s\n' "$suite" >&2; done
    return 1
  fi

  printf 'Discovery parity OK: %d/%d suites under scripts/ covered (%d in this runner).\n' \
    "$total" "$total" "${#UNWIRED_SUITES[@]}"
  return 0
}

parity_failed=0
if ! check_discovery_parity; then
  parity_failed=1
fi

if (( CHECK_PARITY_ONLY == 1 )); then
  exit "$parity_failed"
fi

passed=0
failed=()
for suite in "${UNWIRED_SUITES[@]}"; do
  printf '==> Running %s\n' "$suite"
  if bash "$suite"; then
    passed=$((passed + 1))
  else
    rc=$?
    printf 'FAIL (exit %d): %s\n' "$rc" "$suite" >&2
    failed+=("$suite")
  fi
done

printf 'Summary: %d passed, %d failed (of %d runner suites).\n' \
  "$passed" "${#failed[@]}" "${#UNWIRED_SUITES[@]}"

if (( ${#failed[@]} > 0 )); then
  printf 'Failed suites:\n' >&2
  for suite in "${failed[@]}"; do printf '  - %s\n' "$suite" >&2; done
  exit 1
fi

exit "$parity_failed"
