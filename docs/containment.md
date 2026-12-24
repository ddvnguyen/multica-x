# Containment runbook (M-940 S4)

Moves agent runs to unix user `mmx-agent` and lane-z services to `mmx-ops`,
so a run can no longer read the Owner's SSH, gh, multica or cloudflared files.
Root steps are Owner-only. Nothing here is a security boundary until S4 lands.

## Owner steps (run as root)

1. Review the plan: `scripts/containment/migrate.sh --dry-run`
2. **Apply is disabled (M-1142):** `scripts/containment/migrate.sh --apply` exits
   with an error and changes nothing. The merged S4 migration is unsafe (agent
   daemons stay on `ddv`, lane-z units are disabled without replacements, and
   rollback follows symlinks); do not work around the guard. Do not run
   `--rollback` either until the M-1142 fix lands.
3. Handover (as root): stop/disable the ddv-owned lane-z units:
   `systemctl --user disable --now multica-be-z moct-backend-z multica-daemon-z lane-web-z dsh-z dsh-z-autodeploy.timer lane-z-edge` (run as ddv)
4. Run install-units as mmx-ops: `runuser -u mmx-ops -- scripts/lane-z/install-units.sh`
5. Run one throwaway agent under `mmx-agent` for Claude and Freebuff; verify auth.
6. Run a lane deploy as `mmx-ops`; verify no admin account is needed.
7. Verify: `scripts/containment/verify.sh`

## Rollback

`scripts/containment/migrate.sh --rollback` restores ownership and user units
from the dated backup under `/mnt/workspace/containment/`. The database is not
touched.

## Acceptance (M-984)

- From a run, the Owner's SSH, gh, multica and cloudflared files are unreadable.
- Claude and Freebuff runtimes still work.
- A lane deploy needs no admin account.

## Recommended option taken

Per parent M-940 and spike M-981: two-user split (`mmx-agent` for runs,
`mmx-ops` for lane-z services), shared group `mmx-run` for workspace access,
Owner kept as break-glass admin. Container-per-run is the documented fallback
if a runtime cannot run as `mmx-agent`.