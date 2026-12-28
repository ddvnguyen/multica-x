# Containment phase 1 rehearsal (M-1142)

Reversible, Owner-run (root) rehearsal of the M-940 S4 containment model. It
does **not** touch the live agent daemons, lane-z units, the Owner's files or
the database. Cutover (unit conversion, deploy paths, secret fixes, agent
rebinding, verification) is a later PR.

## What phase 1 creates

`scripts/containment/rehearse.sh --apply`:

1. Creates the system users `mmx-agent` and `mmx-ops` (home `0700`, bash shell)
   and the shared group `mmx-run`; refuses if either user is in `sudo`,
   `libvirt`, `lxd`, `incus-admin`, `kvm` or `docker`.
2. Stages root-owned read-only copies of `node`, `multica`, `gh`, `caddy`,
   `bun`, `claude`, `opencode`, `codebuddy`, `agy` and `pi` under `/opt/mmx/bin`.
   Node CLI entrypoints (`codebuddy`, `pi`) are staged with their package roots
   under `/opt/mmx/lib` and a small `node` wrapper, so they do not depend on
   the Owner's home. Binaries and package trees are read as the Owner (never
   as root), and `/opt/mmx` and `/opt/mmx/bin` are `0755` so `mmx-agent` can
   traverse them.
3. Copies **only named credential/config files** from the Owner's home into
   `/home/mmx-agent` (`0600`), never whole directory trees. Files are read as
   the Owner (`runuser -u ddv -- cat`), never as root, and symlinks in the
   Owner's home are refused, so a planted link cannot hand a root-only file to
   `mmx-agent`:
   - Claude: `.claude/.credentials.json`, `.claude.json`
   - OpenCode: `.local/share/opencode/auth.json`, `.config/opencode/opencode.jsonc`
   - Codebuddy: `.codebuddy/settings.json`, `user-state.json`, `.mcp.json`
   - Antigravity: `.gemini/antigravity-cli/antigravity-oauth-token`,
     `.gemini/jetski-standalone-oauth-token`, `.gemini` settings,
     `.config/antigravity/credential-user-scope`, `plugin-secrets.json`
   - Pi: `.pi/agent/auth.json`, `models.json`, `settings.json`, `mcp.json`

   Not copied in phase 1: Freebuff profiles (`/mnt/workspace/freebuff-profiles`;
   Freebuff Desktop stays uncontained) and the `bili-claude`/`bili-antigravity`
   wrappers in the Owner's home. They are reported as NOT RUN and must be
   added or listed as dropped at cutover.
4. Brings up the `mmx-agent` network namespace (`scripts/containment/netns.sh`):
   private loopback, veth to the host, own `resolv.conf`, and host-side
   nftables default-deny for traffic from the veth to **any host address**
   except the TCP allowlist (`PHASE1_ALLOW_PORTS`, default `3701 3702 8310` —
   local Multica web/API and MOCT). Remote egress is forwarded and masqueraded,
   except forwarded traffic from the veth to `virbr*` (the VM network
   `192.168.122.0/24`) and podman, docker, lxd and incus bridges, which is
   dropped in the `forward` chain. Non-allowlisted traffic to a host address is
   dropped before DNAT, so published container ports are denied too. Because the veth is default-denied and loopback is private, host
   listeners such as code-server `:8097`, dsh-x `:3181` and Freebuff Desktop
   `:4320` are unreachable from the namespace.
5. Installs and starts one throwaway system unit `mmx-phase1-daemon.service`
   (`User=mmx-agent`, `NetworkNamespacePath=/run/netns/mmx-agent`, with the
   namespace's `resolv.conf` bind-mounted over the host resolver file) when a
   dedicated non-Owner member PAT is supplied; otherwise reports the daemon
   test as **NOT RUN**. The unit is considered healthy only after it is active,
   runs as `mmx-agent` inside the namespace, and logs a `registered runtime`
   line.
6. Runs reachability checks from inside the namespace as `mmx-agent`:
   positive DNS/public egress and allowlisted host ports; negative TCP probes
   to every listening excluded host target (`:8097`, `:3181`, `:4320`, `:22`
   on loopback, veth, LAN and tailnet addresses) must fail. It then runs a
   Claude non-interactive probe and `--version` probes for the other staged
   runtimes.
7. Writes `/var/lib/mmx-containment/report.txt`. State, rollback path lists
   and netns state live only in the root-owned `0700` directory
   `/var/lib/mmx-containment` (never `/mnt/workspace`, which `ddv` and agent
   runs can write); `--undo` refuses a state dir or file that is not root-owned
   and parses the state instead of sourcing it.

## Prerequisites

- Root on the host. `iptables`/nftables and `iproute2` installed;
  `net.ipv4.ip_forward=1`.
- For the throwaway daemon: a **dedicated non-Owner member** in the workspace
  with an expiring PAT, and a root-readable token file:

  ```bash
  sudo PHASE1_TOKEN_FILE=/root/phase1-pat.txt \
       PHASE1_SERVER_URL=http://192.168.7.99:3702 \
       PHASE1_APP_URL=http://192.168.7.99:3701 \
       PHASE1_WORKSPACE_ID=<workspace-uuid> \
       scripts/containment/rehearse.sh --apply
  ```

  The token is written to `~mmx-agent/.multica/profiles/phase1/config.json`
  (`0600`) and never printed. Use `PHASE1_ALLOW_PORTS` to override the
  host-port allowlist. If you use `https://multica.ddvnguyen.com`, the
  namespace reaches it as remote tailnet egress (the server is not on this
  host); the local API at `http://192.168.7.99:3702` is allowlisted by
  default.
- Disk: `/opt/mmx/lib` holds root-owned copies of the Codebuddy and Pi package
  trees (~370 MB).

## Run and undo

```bash
scripts/containment/rehearse.sh --dry-run    # plan only, no changes
sudo scripts/containment/rehearse.sh --apply # state defaults to /var/lib/mmx-containment
sudo scripts/containment/rehearse.sh --status # state, netns presence, report path
# read the report, copy it if you want to keep it
sudo scripts/containment/rehearse.sh --undo  # stops/removes the unit, netns, staged/copied files, users it created
```

## Not run in phase 1 (reported as NOT RUN)

- **Push/PR as `mmx-agent`**: blocked on M-988 (GitHub App not created; S1).
  Its App scope is only `multica-x`, `moct` and `deepseek-harness` with
  contents + pull requests, no `workflows` or `actions`.
- **Freebuff**: Freebuff Desktop stays uncontained; headless Freebuff profiles
  live under `/mnt/workspace/freebuff-profiles` and need a runtime account
  created in the UI. Nothing Freebuff is copied in phase 1.
- **bili-claude / bili-antigravity**: custom wrappers are not migrated in
  phase 1; listed as dropped at cutover unless added.
- **Lane deploy as `mmx-ops`**: cutover PR.
- Cutover items from the approved plan: Moct `dsh-lane-deploy.yml` profile
  writes, `lane-lib.sh`/`autodeploy.sh`/`dsh-runtime-ctl.sh` unit handling,
  six Actions runners listed as uncontained, secret scanner in `verify.sh`.
