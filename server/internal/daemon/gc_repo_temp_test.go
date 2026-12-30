package daemon

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeRepoPackFile(t *testing.T, barePath, name string, age time.Duration) string {
	t.Helper()
	path := filepath.Join(barePath, "objects", "pack", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return path
}

func newBareCacheForTempTest(t *testing.T) string {
	t.Helper()
	barePath := filepath.Join(t.TempDir(), "cache.git")
	runGitForGC(t, "", "clone", "--bare", createGCGitRepo(t), barePath)
	return barePath
}

func TestCleanupNewRepoTempFilesKeepsPreexistingAndLocks(t *testing.T) {
	t.Parallel()

	d := newGCTestDaemon(t, http.NewServeMux())
	barePath := t.TempDir()
	old := writeRepoPackFile(t, barePath, "tmp_pack_old", 0)
	before := snapshotRepoMaintenanceArtifacts(barePath)
	created := []string{
		writeRepoPackFile(t, barePath, ".tmp-1-pack-abc.pack", 0),
		writeRepoPackFile(t, barePath, "tmp_idx_new", 0),
		writeRepoPackFile(t, barePath, "tmp_rev_new", 0),
	}
	lock := writeRepoPackFile(t, barePath, "multi-pack-index.lock", 0)
	pack := writeRepoPackFile(t, barePath, "pack-abc.pack", 0)

	d.cleanupNewRepoTempFiles(barePath, before)

	for _, path := range created {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("expected %s to be removed, stat err=%v", path, err)
		}
	}
	for _, path := range []string{old, lock, pack} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected %s to survive: %v", path, err)
		}
	}
}

func TestPruneWorktree_SweepsStaleTempFilesAndDisablesBitmaps(t *testing.T) {
	t.Parallel()

	d := newGCTestDaemon(t, http.NewServeMux())
	barePath := newBareCacheForTempTest(t)
	runGitForGC(t, "", "-C", barePath, "config", "remote.origin.promisor", "true")
	stale := writeRepoPackFile(t, barePath, ".tmp-1-pack-abc.pack", 48*time.Hour)
	fresh := writeRepoPackFile(t, barePath, "tmp_pack_fresh", time.Minute)

	// No pending maintenance: the sweep must run anyway.
	d.pruneWorktree(barePath)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("expected stale temp file to be removed, stat err=%v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("expected fresh temp file to survive: %v", err)
	}
	config, err := os.ReadFile(filepath.Join(barePath, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(string(config)), "writebitmaps = false") {
		t.Errorf("expected bitmap writing to be disabled, config:\n%s", config)
	}
}

func TestPruneWorktree_LeavesBitmapSettingOnFullClone(t *testing.T) {
	t.Parallel()

	d := newGCTestDaemon(t, http.NewServeMux())
	barePath := newBareCacheForTempTest(t)

	d.pruneWorktree(barePath)

	config, err := os.ReadFile(filepath.Join(barePath, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(config)), "writebitmaps") {
		t.Errorf("expected full clone config to be unchanged, config:\n%s", config)
	}
}
