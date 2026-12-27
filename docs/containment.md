# Containment runbook (M-940 S4)

Moves agent runs to unix user `mmx-agent` and lane-z services to `mmx-ops`,
so a run can no longer read the Owner's SSH, gh, multica or cloudflared files.
Root steps are Owner-only. Nothing here is a security boundary until S4 lands.

## Owner steps (run as root)

1. Preview only: `scripts/containment/migrate.sh --dry-run`
2. **Apply is disabled (M-1142):** `scripts/containment/migrate.sh --apply` exits
   with an error and changes nothing. The merged S4 migration is unsafe (agent
   daemons stay on `ddv`, lane-z units are disabled without replacements, and
   rollback follows symlinks); do not work around the guard.

Do not disable the lane-z units or run `--rollback` either. There are no
handover, unit-install, throwaway-run or rollback steps to run while the
migration is disabled; the replacement runbook ships with the M-1142 fix.

## Acceptance (M-984)

- From a run, the Owner's SSH, gh, multica and cloudflared files are unreadable.
- Claude and Freebuff runtimes still work.
- A lane deploy needs no admin account.

## Recommended option taken

Per parent M-940 and spike M-981: two-user split (`mmx-agent` for runs,
`mmx-ops` for lane-z services), shared group `mmx-run` for workspace access,
Owner kept as break-glass admin. Container-per-run is the documented fallback
if a runtime cannot run as `mmx-agent`.