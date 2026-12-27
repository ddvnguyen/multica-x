# CI Runner Infrastructure Setup (M-1032)

## Overview

Self-hosted GitHub Actions runners on flip5-server-03 (ARM64, 7GB RAM) for MMX CI.

## Current State

✅ **Two ARM64 runners operational**
- Runner 1: `/mnt/workspace/runners/1/` (labels `self-hosted,Linux,ARM64,mmx-light`)
- Runner 2: `/mnt/workspace/runners/2/` (labels `self-hosted,Linux,ARM64,mmx-light`)
- Shared cache: `/mnt/workspace/cache/mmx/` (2775 permissions, group mmxcache)

✅ **Code fixes applied** (commit a19fd8b18)
- Infrastructure split: `container_capable` vs `self_hosted` in `decideRunner()`
- mmx-firewall job gates on `container_capable`, not `self_hosted`
- 6 new unit tests added (98/98 pass)

⚠️ **Boot automation pending**
- No systemd (LXC container)
- No crontab available
- Manual startup required after reboot: `/mnt/workspace/runners/start-runners.sh`

## Runner Management

### Start runners
```bash
ssh flip5-server-03
/mnt/workspace/runners/start-runners.sh
```

### Check status
```bash
ssh flip5-server-03 'ps aux | grep "runner[12].*run.sh" | grep -v grep'
```

### View logs
```bash
ssh flip5-server-03 'tail -f /mnt/workspace/runners/1/runner.log'
ssh flip5-server-03 'tail -f /mnt/workspace/runners/2/runner.log'
```

## Known Issues

### 1. Boot Automation (BLOCKED)
**Problem**: LXC container has no systemd init, no crontab. Runners don't auto-start on reboot.

**Workaround**: Manual startup via `/mnt/workspace/runners/start-runners.sh`

**Future fix options**:
- Configure LXC host to run startup script post-boot
- Install cron in container
- Create init script (requires root access to link into runlevels)

### 2. Swap/OOM (INVESTIGATING)
**Status**: zram module loaded but device "busy", cannot reconfigure.

**Current memory**: 7GB total, 5.2GB available, 0B swap.

**Impact**: Jobs requiring >7GB RAM will OOM. Current workloads fit in available memory.

## GitHub Workflow Integration

Two self-hosted pools share the allowlist/fork guard in `scripts/ci-scope.mjs`:

- **`CI_RUNNER`** (`self-hosted,linux,mmx`): container-capable x64 pool on `server-01`. `mmx` label → `container_capable: true` (may run `mmx-firewall`). Build/quality/container jobs use `needs.changes.outputs.runner`.
- **`CI_RUNNER_LIGHT`** (`self-hosted,linux,mmx-light`): non-container ARM64 pool on the phones (`flip5-runner-1/2` on `server-03`, `mmx-s2-1` on `server-02`). Chosen by `scripts/ci-scope-light.mjs` for lint/docs jobs (`frontend-lint`, `vscode-extension`, `docs-test`); `frontend-typecheck` runs on the container-capable `mmx` pool (OOM on ARM64), `script-checks` runs on `ubuntu-latest` (needs Docker), and `frontend-test`/`frontend-views-test` stay on the container-capable `mmx` pool. Labels are validated to never include `mmx`; malformed values fail closed to `ubuntu-latest`. When the variable is unset, light jobs keep using `CI_RUNNER`.
- **Unreviewed deps in PR** → per-run scratch cache directories on self-hosted runners.

## References

- Issue: M-1032 (Infrastructure: Self-hosted CI runners for ARM64)
- PR: https://github.com/ddvnguyen/multica-x/pull/623
- Owner decision 01a28224: Shared caches allowed for CI
- flip5-server-03 specs: ARM64, 7GB RAM, 427GB disk