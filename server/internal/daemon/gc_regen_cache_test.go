package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	"github.com/multica-ai/multica/server/internal/issuestatus"
)

func makeCacheFixture(t *testing.T, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "blob")
	if err := os.WriteFile(file, []byte("cache"), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp := time.Now().Add(-age)
	if err := os.Chtimes(file, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dir, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReapRegenerableCachesRespectsQuietWindowAndSources(t *testing.T) {
	d := newGCTestDaemon(t, nil)
	meta := &execenv.GCMeta{Kind: execenv.GCKindIssue, WorkspaceID: "ws-regen", IssueID: "iss-regen", CompletedAt: time.Now()}
	taskDir := createTaskDir(t, d.cfg.WorkspacesRoot, "ws-regen", "task-regen", meta)
	workdir := filepath.Join(taskDir, "workdir")
	if err := os.MkdirAll(workdir, 0o755); err != nil {
		t.Fatal(err)
	}

	cold := makeCacheFixture(t, filepath.Join(workdir, ".gocache"), 2*time.Hour)
	warm := makeCacheFixture(t, filepath.Join(workdir, "gocache"), 5*time.Minute)
	modules := makeCacheFixture(t, filepath.Join(workdir, "node_modules"), 2*time.Hour)
	source := filepath.Join(workdir, "main.go")
	if err := os.WriteFile(source, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	removed, _, _, complete, _ := d.reapRegenerableCaches(context.Background(), taskDir, false)
	if !complete {
		t.Error("sweep incomplete")
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1 (cold cache only)", removed)
	}
	if _, err := os.Stat(cold); !os.IsNotExist(err) {
		t.Errorf("cold cache should be gone, stat err = %v", err)
	}
	for _, keep := range []string{warm, modules, source} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("must retain %s: %v", keep, err)
		}
	}
}

func TestCacheReapDecisionAndMarker(t *testing.T) {
	d := newGCTestDaemon(t, nil)
	meta := &execenv.GCMeta{Kind: execenv.GCKindIssue, WorkspaceID: "ws-regen", IssueID: "iss-regen", CompletedAt: time.Now()}
	taskDir := createTaskDir(t, d.cfg.WorkspacesRoot, "ws-regen", "task-regen-2", meta)

	updated := time.Now()
	result := IssueGCCheckResult{Found: true, Status: issuestatus.InReview, Category: issuestatus.CategoryStarted, UpdatedAt: updated}
	action, _ := d.gcDecisionIssueResult(taskDir, meta, result)
	if action != gcActionReapRegenerableCaches {
		t.Errorf("in_review action = %v, want reap", action)
	}

	result.Status = issuestatus.InProgress
	action, _ = d.gcDecisionIssueResult(taskDir, meta, result)
	if action == gcActionReapRegenerableCaches {
		t.Error("in_progress must not trigger a cache reap")
	}

	marker := regenerableCacheReapMarker(meta, result.Status, updated)
	if regenerableCacheReapRecorded(taskDir, marker) {
		t.Fatal("marker unexpectedly present")
	}
	if err := writeRegenerableCacheReap(taskDir, marker); err != nil {
		t.Fatal(err)
	}
	if !regenerableCacheReapRecorded(taskDir, marker) {
		t.Error("marker not recorded")
	}
	later := regenerableCacheReapMarker(meta, issuestatus.Done, updated.Add(time.Minute))
	if regenerableCacheReapRecorded(taskDir, later) {
		t.Error("a different transition must get a fresh marker")
	}
}
