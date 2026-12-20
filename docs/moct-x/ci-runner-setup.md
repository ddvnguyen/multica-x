# CI Runner Infrastructure Setup (M-1032)

## Overview

Self-hosted GitHub Actions runners on flip5-server-03 (ARM64, 7GB RAM) for MMX CI.

## Current State

✅ **Two runners operational**
- Runner 1: `/mnt/workspace/runners/1/` (self-hosted, mmx label)
- Runner 2: `/mnt/workspace/runners/2/` (self-hosted, mmx label)
- Shared cache: `/mnt/workspace/cache/mmx/` (2775 permissions, group ci-runners)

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

Runners are labeled `mmx` and `self-hosted`. Workflow decision logic:

```javascript
// scripts/ci-scope.mjs
decideRunner({
  labels: ['mmx', 'self-hosted'],
  self_hosted_allowlist: ['ddvnguyen'],
  mmx_labels: ['mmx']
})
```

- **mmx label** → sets `container_capable: true` (can run mmx-firewall)
- **ARM64 label** → `container_capable: false` (no mmx-firewall)
- **Unreviewed deps in PR** → fallback to hosted runner for security

## References

- Issue: M-1032 (Infrastructure: Self-hosted CI runners for ARM64)
- PR: https://github.com/ddvnguyen/multica-x/pull/623
- Owner decision 01a28224: Shared caches allowed for CI
- flip5-server-03 specs: ARM64, 7GB RAM, 427GB disk