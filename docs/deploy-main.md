# Main stack deploy

## Production is on server-01 (2026-12-27)

The workflow builds on server-00 and then runs
`scripts/deploy-server01.sh <tag> <sha> [--dry-run]`, which imports the images
on server-01, backs up the database, rebuilds `app-live` and `web-live`, checks
health, and rebuilds the previous images if a check fails. It first refuses
(dry run included) unless uploads are in S3 or on an attached disk, because a
rebuild wipes the container root disk. Daemons on the other hosts
(`ddv-server`, `mi12s-server-02`, `flip5-server-03`) are rolled out by the
`multica-daemon-rollout` Komodo Action (below). The sections below that
describe `deploy-main.sh` apply to the old server-00 stack only.

### Deploy from Komodo

`scripts/komodo-deploy-server01.sh <sha> [dry_run]` is the same release without
GitHub Actions: green-CI gate, image build, `deploy-server01.sh`, then the
`production` tag. It dry-runs unless `dry_run` is `0`. A dry run needs images
already built for that commit.

One-time setup:

1. On server-00, as the Periphery user:
   `git clone https://github.com/ddvnguyen/multica-x /mnt/workspace/komodo/multica-x`.
   That user needs `gh` with push access, SSH to `cachyos-server-01`, and
   `podman`, `node`, `jq` and `zstd`.
2. In Komodo, add Action `multica-deploy`, built like `dsh-lane-deploy`, with
   arguments `sha` and `dry_run` (default `1`). Reject anything but 40 hex
   characters and `0`/`1` before putting them in this server-00 command:
   `cd /mnt/workspace/komodo/multica-x && git fetch -q origin multica-moct && git checkout -q --detach origin/multica-moct && bash scripts/komodo-deploy-server01.sh <sha> <dry_run>`

Rollback: run it with the previous commit. The database is not restored.

### Fleet daemon rollout from Komodo

`scripts/komodo-deploy-daemons.sh <sha> [dry_run] [hosts] [--force]` rolls the
`multica` CLI binary out to the runtime host daemons from a green
`multica-moct` commit, without rebuilding `server-01`. `dry_run` defaults to
`1`; `hosts` defaults to `all` (or a comma-separated subset of `ddv-server`,
`mi12s-server-02`, `flip5-server-03`); `--force` skips the drain wait on
single-daemon hosts. The commit must be an ancestor of `origin/multica-moct`
with a green push CI run; the script builds `linux/amd64` and `linux/arm64`
once with the `mmx-version.mjs --commit <sha>` tag from a detached worktree at
`<sha>` (never the checkout tip), swaps each binary keeping a `.bak` copy, and
verifies that live `/health` and `multica runtime list` report the exact tag on
every online runtime of the target hosts. Without `--force`, a missing drain
credential or a non-200 `/drain/retire` fails closed before restarting (and
restores the previous binary on `flip5-server-03`).

Per host:

- **`ddv-server` (`amd64`):** `dsh-runtime-ctl.sh rollout <next-gen>` (blue-green,
  inherits the predecessor generation's env) plus an atomic swap of
  `~/.local/bin/multica` with drain/restart of `multica-daemon.service`.
- **`mi12s-server-02` (`arm64`):** atomic swap of `/usr/local/bin/multica`
  (`.bak` kept), drain via `/drain/begin` + wait until drained, then restart
  (`MULTICA_MI12S_RESTART_CMD`, default `sudo -n sv -w 60 restart multica`; the
  host runs runit). The drain file whose port answers is used, so stale files
  from earlier daemon homes are ignored.
  A missing drain credential aborts before the swap unless `--force` is given.
- **`flip5-server-03` (`arm64`):** atomic swap of `/usr/local/bin/multica` as
  `ddv`, then `POST /drain/retire` against the daemon drain file and wait for
  the runit restart. The drain file is `0600` for user `multica` and `sudo` does
  not work over SSH there (`nosuid`), so the script reads it by SSH as that user
  (`MULTICA_FLIP5_DRAIN_SSH`, default `multica@flip5-server-03`;
  `MULTICA_FLIP5_DRAIN_PATH`). A missing
  drain credential aborts before the swap, and a non-200 `/drain/retire`
  restores the previous binary and aborts without restarting. Do not use `--force` on
  this host: its restart command needs `sudo`, which does not work there.

Register Komodo Action `multica-daemon-rollout` on `server-00` like
`multica-deploy`, with arguments `sha`, `hosts` (default `all`) and `dry_run`
(default `1`), rejecting anything but a 40-char hex SHA, a valid host list,
and `0`/`1`:

`cd /mnt/workspace/komodo/multica-x && git fetch -q origin multica-moct && git checkout -q --detach origin/multica-moct && bash scripts/komodo-deploy-daemons.sh <sha> <dry_run> <hosts>`

Run `dry_run=1` first: it validates the SHA/CI, prints each host's live binary
version, drain port, `active_task_count` and `cli_version`, and changes
nothing. Optionally chain `multica-deploy` → `multica-daemon-rollout` in a
Komodo Procedure `multica-release-all`; `deploy-server01.sh` skips its own
daemon update when `SKIP_LOCAL_DAEMON_UPDATE=1`.

Rollback: re-run the Action with the previous green `sha` (`dry_run=0`), or on
a host copy `/usr/local/bin/multica.bak` (or `~/.local/bin/multica.bak` on
`ddv-server`) back over `multica` and restart the daemon (on `flip5-server-03`
restore the binary then `POST /drain/retire` so runit restarts it).

### Daemon version-parity gate

A daemon rollout counts as delivered only when every daemon host runs the same
CLI build with the same run-lease configuration. `scripts/daemon-parity.mjs` is
that gate: a node-only check (node 22, no dependencies) over
`multica runtime list --output json`. It groups runtimes by host — each
runtime's `custom_name` — and fails on:

- a host with no online runtimes, or mixed CLI builds within one host;
- `run_lease_slice` / `run_lease_grace` metadata that is absent, unparseable,
  or inconsistent within a host or across hosts. The daemon stamps its
  effective durations into the register payload and the server persists them
  in runtime metadata (see `server/internal/handler/run_lease_mmx.go`);
- an `--expect-grace <dur>` mismatch;
- with `--contains <sha>`, a host whose deployed short SHA is not `<sha>` or
  a descendant of it (checked with `git merge-base --is-ancestor` in
  `--repo`, default the repository root).

Exit codes: `0` parity, `1` drift, `2` the check could not run (bad arguments,
CLI failure, git failure). Any finding fails the gate — including hosts whose
runtimes do not yet stamp lease keys — so the gate stays red until every host
has been rolled out with the new daemon.

Usage: `node scripts/daemon-parity.mjs [--hosts h1,h2,h3]
[--expect-grace <dur>] [--contains <sha>] [--repo <path>] [--cli <path>]
[--json]`. Hosts default to the fleet `00-ddv-server`, `02-xiaomi12s-server`,
`03-flip5-server`; override with `--hosts` or `DAEMON_PARITY_HOSTS`.

Rollout rule: daemon changes under `server/cmd/multica` or
`server/internal/daemon` are delivered only when
`node scripts/daemon-parity.mjs --contains <merge-sha>` exits `0` on all hosts
after `scripts/komodo-deploy-daemons.sh` completes. Deploy the server first
(`multica-deploy` / `scripts/deploy-server01.sh`): the new server persists the
lease fields the daemon announces, while an old server silently drops them —
the gate stays blind until the server catches up.

`deploy-main.yml` manually builds (or uses staged) backend and web images, then
deploys them with `scripts/deploy-main.sh`. The deploy job runs on a dedicated
host runner because it must control Podman and `systemctl --user`; never run it
inside a Multica daemon task.

## One-time GitHub setup

1. In `ddvnguyen/multica-x`, open **Settings → Environments → New environment**
   and create `main-prod`.
2. Add the Owner as the only required reviewer and disable administrator
   bypass. This allows the Owner to approve a deployment they dispatched while
   preventing an administrator from bypassing the approval gate.
3. Under **Deployment branches and tags**, select **Selected branches and
   tags**. Add a branch rule for `multica-moct` and a tag rule for `*`. This
   environment policy independently restricts which workflow refs may deploy.
   The environment gate protects the entire self-hosted job, including
   checkout and image builds.
4. Under **Settings → Actions → Runners**, create a repository-level Linux
   x64 runner named `ddv-server-main` with the additional label `multica-main`.
   Install its files in `/mnt/workspace/runners/multica-main`, and configure its
   work directory as `/mnt/workspace/runners/multica-main/_work`. Keep runner
   credentials in the runner's local `.credentials` files; do not put tokens
   in the repository, workflow, or unit file.

   From that runner directory, run `config.sh` and paste the one-time
   registration token when prompted so it does not enter shell history:

   ```sh
   ./config.sh --url https://github.com/ddvnguyen/multica-x \
     --name ddv-server-main --labels multica-main \
     --work /mnt/workspace/runners/multica-main/_work --unattended
   ```

Run the runner as the `ddv` user using a systemd **user** service. Enable user
services after logout and provide the runtime directory; otherwise
`systemctl --user` cannot manage the main stack from an Actions job:

```sh
loginctl enable-linger ddv
mkdir -p /mnt/workspace/tmp/multica-main-actions \
  /mnt/workspace/runners/multica-main/_work \
  ~/.config/systemd/user
```

Create `~/.config/systemd/user/multica-main-runner.service`:

```ini
[Unit]
Description=GitHub Actions runner for main Multica deploys
After=network-online.target

[Service]
Type=simple
WorkingDirectory=/mnt/workspace/runners/multica-main
Environment=TMPDIR=/mnt/workspace/tmp/multica-main-actions
Environment=XDG_RUNTIME_DIR=%t
ExecStart=/mnt/workspace/runners/multica-main/run.sh
Restart=always
RestartSec=5
KillMode=process

[Install]
WantedBy=default.target
```

Then enable it as `ddv`:

```sh
systemctl --user daemon-reload
systemctl --user enable --now multica-main-runner.service
systemctl --user status multica-main-runner.service
```

The runner user must be able to access rootless Podman, the main stack's
`.env`, the database container, `/mnt/containers`, `/mnt/workspace`, and the
user systemd manager. Confirm its process tree is independent of
`multica-daemon.service`. All action workspaces, caches, temp files, and deploy
backups must remain on `/mnt/workspace`.

## No task drain (Owner directive, M-715, 2026-12-03)

Production deploys never drain and are always forced: the workflow calls
`scripts/deploy-main.sh <tag> <sha> 0 --force`. The daemon stops at once and
running agent tasks are cancelled.

- `deploy-main.yml` has no `drain_timeout_seconds` or `force` input. Do not
  pass them (GitHub rejects unknown inputs) and do not add them back.
  `scripts/deploy-main.test.sh` fails if either returns.
- Do not pass a positive drain value when running the script by hand.
- Reason: draining caused more failures than it prevented. For example, runs
  46693578376 and 46868175423 aborted after 600 s with tasks still active, and
  46848705512 lost the drain lease. Each needed another dispatch.
- Cost: every run in flight is cancelled, including the one that dispatched the
  deploy if its daemon is on this stack. Dispatch, then verify from a later run
  (an expiring wakeup); do not block on `gh run watch`.

The drain code in the script and daemon is still present but unused by CI.
Restoring it as an option needs a new Owner decision.

## Dispatch

Go to **Actions → Deploy main Multica → Run workflow**. Choose a dispatch ref
of `multica-moct` or a single-component tag and set:

- **image_tag**: the exact output of `node scripts/mmx-version.mjs --commit <source_ref>`
  for the dispatched ref — it becomes both the image tag and the backend/daemon
  version. The workflow's validate job rejects any other value with the expected
  string, and `deploy-main.sh` fails preflight when the embedded sha9 differs
  from `source_ref`'s commit (M-539: `main-0.11.1-7239fad88` shipped commit
  `4bdc0890c`), so a stale tag from an older commit can never deploy.
- **source_ref**: `multica-moct` or `refs/tags/<tag>` with no slash in the tag
  name; the workflow records its full commit SHA and builds both images from it.
- **image_source**: `build` (default) builds locally after environment approval;
  `staged` uses local images that already carry matching OCI revision and
  version labels.
- **dry_run**: defaults to false. Set it to true to build/validate the selected
  staged images and print the complete deploy plan without building images,
  backups, or service changes. `dry_run=true` requires `image_source=staged`.

The script refuses to run when its process ancestry or cgroup identifies
`multica-daemon.service`. On success it checks backend commit/version, migration
readiness at `/healthz`, web HTTP 200, and daemon CLI version. Rollback restores
the previous `.env` and daemon binary and brings the stack back up. It retains
the `pg_dump -Fc` backup for an operator and never restores the database
automatically.

The script reads `BACKEND_PORT` and `FRONTEND_PORT` from the stack `.env`,
defaulting to `3702` and `3180`. The `MULTICA_IMAGE_TAG` update only rewrites
that one line, so operator-set flags such as `FF_AGENT_ROLE_TYPE=true` survive
every deploy — but the flag only reaches the backend if the stack's
`compose.yml` maps it (`FF_AGENT_ROLE_TYPE:` under the backend `environment`,
a bare flag like the other `FF_` ones so an unset value stays absent instead of
being pinned off, mirroring `docker-compose.selfhost.yml`). Keep both the
`.env` value and the compose mapping, or the next deploy serves the Role UI
dark despite the flag (M-539).

## Dry run and rollback

On ddv-server, from a shell independent of the daemon, stage the selected
backend and web images with `org.opencontainers.image.revision` and
`org.opencontainers.image.version` labels, then run:

```sh
bash scripts/deploy-main.sh <image-tag> <full-40-character-commit-sha> 0 --force --dry-run
```

The dry run performs the read-only preflight and prints the ordered deploy and
rollback plan; it does not create directories, back up data, or change service
state. Save its output with the deployment record. Backups are created under
`/mnt/workspace/multica-main-backups/<UTC timestamp>.*` with mode 700. If
automatic rollback reports a failure, use that directory's `.env` and
`multica` files to restore the prior configuration/binary, run
`podman compose up -d` from `~/.local/share/multica`, then start
`multica-daemon.service`. Review the database dump separately; never restore it
without deciding how to preserve writes made after the dump.
