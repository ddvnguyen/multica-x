# Containment runbook (M-940 S4)

Moves agent runs to unix user `mmx-agent` and lane-z services to `mmx-ops`,
so a run can no longer read the Owner's SSH, gh, multica or cloudflared files.
Root steps are Owner-only. Nothing here is a security boundary until S4 lands.

## Owner steps (run as root)

1. Review the plan: `scripts/containment/migrate.sh --dry-run`
2. Apply: `scripts/containment/migrate.sh --apply`
3. Convert lane-z user units to system units with `User=mmx-ops`, `Group=mmx-ops`,
   `WorkingDirectory` under `/mnt/workspace/clouds/dsh-z`, and explicit
   `EnvironmentFile`. Enable them: `systemctl daemon-reload && systemctl enable --now ...`
4. Run one throwaway agent under `mmx-agent` for Claude and Freebuff; verify auth.
5. Run a lane deploy as `mmx-ops`; verify no admin account is needed.
6. Verify: `scripts/containment/verify.sh`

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