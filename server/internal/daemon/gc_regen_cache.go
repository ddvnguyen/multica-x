package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/issuestatus"
)

// regenerableCacheQuietWindow is the maximum mtime age a cache directory may
// have to be reaped. A file touched inside the window means a task may still
// be using the cache, so the sweep leaves it for a later tick.
const regenerableCacheQuietWindow = 60 * time.Minute

const regenerableCacheReapFile = ".gc_regen_cache_reap"

// isRegenerableCacheReapStatus reports whether an issue has reached a status
// whose task no longer needs its build caches. in_review and blocked are
// "started" categories, so issueGCLifecycle deliberately ignores them; this
// reaper is narrower than a full task cleanup and is allowed to act there.
// The gc-check wire projects custom statuses onto these built-in keys.
func isRegenerableCacheReapStatus(result IssueGCCheckResult) bool {
	switch result.Status {
	case issuestatus.InReview, issuestatus.Blocked, issuestatus.Done, issuestatus.Cancelled:
		return true
	default:
		return false
	}
}

// regenerableCacheReapMarker keys a sweep to one status transition, so a card
// sitting in review is swept once on entry rather than on every GC cycle. A
// later re-entry has a fresh updated_at and therefore a fresh marker.
func regenerableCacheReapMarker(meta *execenv.GCMeta, status string, updatedAt time.Time) [sha256.Size]byte {
	return sha256.Sum256(fmt.Appendf(nil, "v1:%q:%q:%q:%q:%v", meta.IssueID, meta.WorkspaceID,
		status, updatedAt.UTC().Format(time.RFC3339Nano), RegenerableGoCachePatterns))
}

func regenerableCacheReapRecorded(taskDir string, marker [sha256.Size]byte) bool {
	path := filepath.Join(taskDir, regenerableCacheReapFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(marker)) {
		return false
	}
	saved, err := os.ReadFile(path)
	return err == nil && bytes.Equal(saved, marker[:])
}

func writeRegenerableCacheReap(taskDir string, marker [sha256.Size]byte) error {
	path := filepath.Join(taskDir, regenerableCacheReapFile)
	tmp, err := os.CreateTemp(filepath.Dir(path), regenerableCacheReapFile+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(marker[:]); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// dirNewestModTime returns the newest mtime below root. Linked directories are
// skipped so a link to a busy external tree cannot block reclamation forever.
// A read failure is returned so callers fail closed.
func dirNewestModTime(ctx context.Context, root string) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			return err
		}
		if entry.IsDir() {
			info, lerr := os.Lstat(path)
			if lerr != nil {
				return lerr
			}
			if info.Mode()&linkedDirModes != 0 && path != root {
				return filepath.SkipDir
			}
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return newest, err
}

// reapRegenerableCaches sweeps only the narrow Go/pnpm cache patterns. It
// deliberately does not use DefaultGCArtifactPatterns, which includes
// node_modules and source-like build outputs that this policy must preserve.
func (d *Daemon) reapRegenerableCaches(ctx context.Context, taskDir string, dryRun bool) (removed int, bytes int64, perPattern map[string]int, complete bool, removedPaths map[string]int64) {
	matcher := newArtifactMatcher(RegenerableGoCachePatterns, nil)
	matcher.newestMTimeBefore = time.Now().Add(-regenerableCacheQuietWindow)
	removed, bytes, perPattern, complete, removedPaths = d.sweepTaskArtifactsWithMode(ctx, taskDir, matcher, dryRun)
	return
}

// logReapDebug emits the skip reason only at debug level, keeping the normal
// GC log quiet for caches that are still warm.
func logReapDebug(ctx context.Context, d *Daemon, path, pattern string, newest time.Time) {
	if d.logger.Enabled(ctx, slog.LevelDebug) {
		d.logger.DebugContext(ctx, "gc: regenerable cache retained (recently touched)",
			"path", path, "pattern", pattern, "newest_mtime", newest)
	}
}
