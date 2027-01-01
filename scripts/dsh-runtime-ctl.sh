#!/usr/bin/env bash
# dsh-runtime-ctl — thin shim (M-1310): forwards everything to
# multica-daemon-ctl.sh --flavor dsh.
#
# The full generational rollout implementation (multi-predecessor drain
# chains, runit backend, EXCLUDE_PROVIDERS, MAX_CONCURRENT_GENS) now lives
# in scripts/multica-daemon-ctl.sh. This shim exists so existing callers
# (komodo-deploy-daemons.sh, operator runbooks, docs) keep working with the
# historic entry point.
#
#   dsh-runtime-ctl rollout <gen> --binary <path> [--sha <sha>] [--from-main]
#       [--wait-seconds N] [--drain-seconds N] [--force] [--dry-run]
#   dsh-runtime-ctl status
#   dsh-runtime-ctl next-gen
#
# Legacy environment is passed through untouched — multica-daemon-ctl.sh
# reads the same variables under --flavor dsh:
#   DSH_RUNTIME_ROOT, DSH_RUNTIME_UNIT_SRC, DSH_RUNTIME_EXTRA_ENV,
#   DSH_RUNTIME_PROFILE_CONFIG_SRC, SYSTEMCTL_BIN, SYSTEMD_USER_DIR,
#   CURL_BIN, RUNIT_SVDIR, SV_CMD, RUNIT_PRIV.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CTL="$SCRIPT_DIR/multica-daemon-ctl.sh"

if [[ ! -f "$CTL" ]]; then
  printf 'dsh-runtime-ctl: %s not found next to this shim\n' "$CTL" >&2
  exit 1
fi

exec bash "$CTL" --flavor dsh "$@"