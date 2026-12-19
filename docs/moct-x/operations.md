# Operations

Verified against `multica-moct` at `ac8a04078`. Consult
[the lane runbook](../../deploy/dsh-z/README.md) for prerequisites and current
operator procedure; deployment changes a live lane.

Lane z is the proving deployment described by `deploy/dsh-z/README.md:1-23`.
The repository records its own backend, MOCT and daemon configuration in
`deploy/dsh-z/dsh-z.env`; production dsh-x is outside the scope of that script.
The lane deploy command is:

```sh
bash deploy/dsh-z/deploy.sh
```

The script builds releases, migrates, installs units and performs health checks
(`deploy/dsh-z/deploy.sh:118,207,262,599-603`). The lane helper strips
`MULTICA_*` environment variables before invoking the CLI
(`deploy/dsh-z/lane-cli.sh:5-14`); use it for lane CLI operations.

## Configuration and health

Names only: `DATABASE_URL`, `MULTICA_BIND_HOST` configure the server
(`server/cmd/server/main.go:375,395`); `MOCT_BASE_URL` and `MESSAGE_SINK`
configure daemon memory and transcript behavior (`server/internal/daemon/config.go:644-653`).
`MULTICA_DSH_SERVER_URL` and `MULTICA_DSH_TOKEN` are proxy fallbacks
(`packages/dsh-plugin/src/proxy.ts:90-94`). Lane secrets and other settings
are named in `deploy/dsh-z/dsh-z.env` and the deploy script; do not publish values.

The Multica server exposes `/health`, `/readyz` and `/healthz`
(`server/cmd/server/router.go:1447-1449`). The deploy checks the Multica
health endpoints and MOCT `/team/v1/health` (`deploy/dsh-z/deploy.sh:599-603`).

## Common failures

- **Missing memory:** inspect the init-context memory reason and daemon log;
  malformed URL or inject errors leave the run without memory
  (`server/internal/daemon/moct_memory.go:82-106`).
- **Plugin installation fails or affects another lane:** the lane runbook
  describes the historical postinstall cross-lane hazard and the profile's
  pnpm shim (`deploy/dsh-z/README.md:68-84`). The repo pins pnpm 10.28.2
  (`package.json:38`); the runbook records a web profile built with pnpm 12.14.0
  (`deploy/dsh-z/README.md:78-84`). Follow the runbook rather than sharing a
  profile's installation with another lane.
- **Backend is not ready:** deploy waits for readiness and prints its unit's
  journal tail on failure (`deploy/dsh-z/deploy.sh:324-329`).
- **Wrong lane:** use the lane CLI wrapper and inspect its target before any
  state-changing operation (`deploy/dsh-z/lane-cli.sh:5-14`).

## Generational dsh runtime (M-916 S5b)

The `dsh` provider — and only `dsh` — runs on generational
`multica-daemon-dsh@<gen>.service` units
(`deploy/systemd/multica-daemon-dsh@.service`), driven by
`scripts/dsh-runtime-ctl.sh`. Every other provider stays on the main
`multica-daemon.service`; the template drop-in
`deploy/systemd/m828-single-runtime.conf` pins `MULTICA_DSH_PATH` to a
nonexistent path there once the split is applied on the host.

- **First split (`--from-main`):** `rollout 1 --from-main` drains the main
  daemon first (`/drain/begin` on its drain credential), installs the
  m828 drop-in, restarts the main daemon without `dsh`, and only then
  starts gen 1 — starting gen 1 first would orphan-fail the main
  daemon's live dsh tasks under the shared runtime row.
- **Rollout:** `scripts/dsh-runtime-ctl.sh rollout <gen+1> --binary <multica> --sha <sha>`
  stages an immutable `releases/<sha>` binary under
  `~/.multica/dsh-runtime/`, seeds the per-gen profile's `config.json`
  from the default profile, writes `gens/<gen>/env`
  (`MULTICA_DAEMON_PROVIDERS=dsh`, per-gen drain file, the shared
  per-machine `daemon_id`, the predecessor's instance id + address for a
  liveness probe, and the main daemon's runtime environment passed
  through from the ctl's own environment — `PATH`,
  `MULTICA_WORKSPACES_ROOT`, `TMPDIR`, `MULTICA_DSH_PATH`,
  `MOCT_BASE_URL`, caches; `DSH_RUNTIME_EXTRA_ENV` appends a file), then
  enables + starts the new generation on its own `dsh-gen<gen>` profile
  (profile-derived health port, ephemeral fallback on collision; the
  actual port is read from the per-gen drain file), waits until
  `/health` reports `status:"running"` (stopping the successor if it
  never gets there), then retires the predecessor via `POST /drain/retire`
  (permanent claim barrier; finishes active tasks, drains the terminal
  report store, exits 0 without deregistering) and disables its unit.
  It never kills a daemon; `--dry-run` prints the plan. A successor
  reports the predecessor to recover-orphans / held-task recovery only
  after probing its `/health` live, and only while it answers.
- **Status:** `scripts/dsh-runtime-ctl.sh status`.
- **Split verify (host, after `--from-main`):** a dsh task runs on the
  generational unit and a non-dsh provider still runs on the main daemon.
- **Rollback:** restore the previous `m828` drop-in
  (`MULTICA_DSH_PATH=<dsh-wrapper>`, `MESSAGE_SINK=dsh`), restart the
  main daemon, and stop the generational units.
- **Not yet done:** the disabled S3-C detached scope
  (`server/pkg/agent/dsh_detached*.go`,
  `server/internal/daemon/detached_recover.go`) is deleted only after a
  live blue-green rollout proves the lane checks (long task survives a
  backend restart and a `<gen+1>` rollout, successor runs concurrently,
  predecessor exits 0 on idle); until then it remains the fallback.

## Unverified

- Live lane state, credentials, production topology and current profile package
  manager version were not inspected. The deployment command was not run.
- CI behavior and external services were not re-exercised for this document.
