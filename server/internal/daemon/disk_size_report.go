package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// DefaultDiskSizeReportInterval is the cadence of the size-by-class report.
// It is deliberately daily: the numbers move slowly and a full workdir scan is
// not cheap, so there is no reason to pay for it on every GC tick.
const DefaultDiskSizeReportInterval = 24 * time.Hour

// DiskSizeClasses is a point-in-time footprint breakdown of the shared caches
// and managed workdirs. The daemon logs it as one structured line; operators
// can trend it to confirm that a shared cache stops per-task copies growing.
type DiskSizeClasses struct {
	GeneratedAt        time.Time
	GoBuildCacheBytes  int64
	GoModuleCacheBytes int64
	PnpmStoreBytes     int64
	WorkdirBytes       int64
}

// applySharedPnpmStoreEnv enforces the one pnpm store for a managed task.
// Called AFTER the agent's custom_env is layered so an agent cannot point pnpm
// at a new per-workdir store; the daemon's choice wins (M-991, scope item 2).
func applySharedPnpmStoreEnv(env map[string]string, storeDir string) {
	if env == nil || storeDir == "" {
		return
	}
	env["npm_config_store_dir"] = storeDir
}

// applySharedGoCacheEnv pins Go's build cache, module cache, and build temp
// directory for a managed task (M-1012). Called AFTER the agent's custom_env
// is layered so an agent cannot point Go at a new per-workdir cache. GOTMPDIR
// uses the task's own temp dir rather than a subdir of the shared cache root:
// Go does not clean GOTMPDIR after a SIGKILL, and the shared cache root is
// never pruned (Owner decision 01a28224), while the task temp dir is already
// reaped on exit and by the GC sweep. Confined sandboxes that cannot write the
// shared cache root (dsh workspace-write, reasonix --workspace-only, macOS and
// Windows codex workspace-write) keep their own private caches; granting them
// the shared root would weaken workspace isolation.
func applySharedGoCacheEnv(env map[string]string, cacheRoot, taskTempDir string) {
	if env == nil || cacheRoot == "" {
		return
	}
	env["GOCACHE"] = filepath.Join(cacheRoot, "go-build")
	env["GOMODCACHE"] = filepath.Join(cacheRoot, "go-mod")
	if taskTempDir != "" {
		env["GOTMPDIR"] = taskTempDir
	}
}

// ensureSharedGoCacheDirs creates the shared Go cache directories best-effort
// so the first build on a fresh host has a writable destination (M-1012).
func ensureSharedGoCacheDirs(cacheRoot string, logger *slog.Logger) {
	if cacheRoot == "" {
		return
	}
	for _, name := range []string{"go-build", "go-mod"} {
		dir := filepath.Join(cacheRoot, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			logger.Warn("shared Go cache dir unavailable", "dir", dir, "error", err)
		}
	}
}

// collectDiskSizeClasses measures each class independently. A missing or
// unreadable class stays zero and is logged separately by the caller — a
// partial report is more useful than no report at all.
func (d *Daemon) collectDiskSizeClasses(ctx context.Context) DiskSizeClasses {
	out := DiskSizeClasses{GeneratedAt: time.Now()}
	type sizeClass struct {
		dir   string
		bytes *int64
	}
	var classes []sizeClass
	if root := d.cfg.SharedCacheRoot; root != "" {
		classes = append(classes,
			sizeClass{filepath.Join(root, "go-build"), &out.GoBuildCacheBytes},
			sizeClass{filepath.Join(root, "go-mod"), &out.GoModuleCacheBytes},
		)
	}
	if store := d.cfg.SharedPnpmStoreDir; store != "" {
		classes = append(classes, sizeClass{store, &out.PnpmStoreBytes})
	}
	for _, c := range classes {
		size, err := dirSizeContext(ctx, c.dir)
		if err != nil {
			d.logger.Warn("disk size report: class scan failed", "dir", c.dir, "error", err)
			continue
		}
		*c.bytes = size
	}
	if d.cfg.WorkspacesRoot != "" {
		report, err := ScanDiskUsage(d.cfg.WorkspacesRoot, d.cfg.GCArtifactPatterns)
		if err != nil {
			d.logger.Warn("disk size report: workdir scan failed", "root", d.cfg.WorkspacesRoot, "error", err)
		} else {
			out.WorkdirBytes = report.TotalSizeBytes
		}
	}
	return out
}

// logDiskSizeClasses emits the daily structured report line.
func (d *Daemon) logDiskSizeClasses(ctx context.Context) {
	classes := d.collectDiskSizeClasses(ctx)
	d.logger.Info("disk size report",
		"generated_at", classes.GeneratedAt.Format(time.RFC3339),
		"go_build_cache_bytes", classes.GoBuildCacheBytes,
		"go_module_cache_bytes", classes.GoModuleCacheBytes,
		"pnpm_store_bytes", classes.PnpmStoreBytes,
		"workdir_bytes", classes.WorkdirBytes,
		"shared_pnpm_store", d.cfg.SharedPnpmStoreDir,
	)
}

// diskSizeReportLoop runs once shortly after startup and then daily. It never
// deletes anything: the report exists to measure cache efficiency only.
func (d *Daemon) diskSizeReportLoop(ctx context.Context) {
	interval := d.cfg.DiskSizeReportInterval
	if interval <= 0 {
		d.logger.Info("disk size report: disabled")
		return
	}
	if err := sleepWithContext(ctx, 30*time.Second); err != nil {
		return
	}
	d.logDiskSizeClasses(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.logDiskSizeClasses(ctx)
		}
	}
}
