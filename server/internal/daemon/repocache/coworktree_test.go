package repocache

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/coworktree"
)

// writeRecordingShim writes an executable "git-coworktree" shim that appends its
// invocation to a marker file and then exits with the given code. It does NOT
// create the checkout, so the seam must fall back to stock for a real result.
func writeRecordingShim(t *testing.T, dir string, exitCode int) string {
	t.Helper()
	marker := filepath.Join(dir, "shim-calls.log")
	body := "#!/bin/sh\n" +
		"echo \"$@\" >> " + marker + "\n" +
		"exit " + itoa(exitCode) + "\n"
	path := filepath.Join(dir, "git-coworktree")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

// TestCreateWorktreeCoworktreeFlagOffUsesStock verifies the default (off) keeps
// the stock path: no seam is installed, and CreateWorktree succeeds exactly as
// before. This is the zero-behaviour-change guarantee.
func TestCreateWorktreeCoworktreeFlagOffUsesStock(t *testing.T) {
	src := createTestRepo(t)
	cache := New(t.TempDir(), testLogger())
	if err := cache.Sync("ws-ct", []RepoInfo{{URL: src}}); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	// No SetCoworktreeSeam call: the cache defaults to OffSeam.
	res, err := cache.CreateWorktree(WorktreeParams{
		WorkspaceID: "ws-ct",
		RepoURL:     src,
		WorkDir:     t.TempDir(),
		AgentName:   "Agent",
		TaskID:      "01950000-0000-7000-8000-0000000000aa",
	})
	if err != nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	if res.Path == "" {
		t.Fatal("empty worktree path")
	}
}

// TestCreateWorktreeCoworktreeShimFailureFallsBackToStock verifies that when the
// shim is configured but fails, CreateWorktree still succeeds via the stock
// worktree add, and the shim was actually invoked.
func TestCreateWorktreeCoworktreeShimFailureFallsBackToStock(t *testing.T) {
	src := createTestRepo(t)
	cacheRoot := t.TempDir()
	cache := New(cacheRoot, testLogger())
	if err := cache.Sync("ws-ct", []RepoInfo{{URL: src}}); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	shimDir := t.TempDir()
	shim := writeRecordingShim(t, shimDir, 3)
	seam := coworktree.NewSeam(coworktree.Settings{Mode: coworktree.ModePath, BinaryPath: shim}, nil).
		WithReflinkProbe(func(string) bool { return true })
	cache.SetCoworktreeSeam(seam)

	res, err := cache.CreateWorktree(WorktreeParams{
		WorkspaceID: "ws-ct",
		RepoURL:     src,
		WorkDir:     t.TempDir(),
		AgentName:   "Agent",
		TaskID:      "01950000-0000-7000-8000-0000000000bb",
	})
	if err != nil {
		t.Fatalf("CreateWorktree after shim failure: %v", err)
	}
	if res.Path == "" {
		t.Fatal("empty worktree path")
	}
	// The shim must have been invoked (and failed), proving the seam ran.
	marker := filepath.Join(shimDir, "shim-calls.log")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("shim was not invoked: %v", err)
	}
}

// TestCreateWorktreeCoworktreeSparseStaysStock verifies a sparse checkout is
// never routed through the shim, even when the flag enables it.
func TestCreateWorktreeCoworktreeSparseStaysStock(t *testing.T) {
	src := createMonorepoFixture(t)
	cacheRoot := t.TempDir()
	cache := New(cacheRoot, testLogger())
	if err := cache.Sync("ws-ct", []RepoInfo{{URL: src}}); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	shimDir := t.TempDir()
	shim := writeRecordingShim(t, shimDir, 0)
	seam := coworktree.NewSeam(coworktree.Settings{Mode: coworktree.ModePath, BinaryPath: shim}, nil).
		WithReflinkProbe(func(string) bool { return true })
	cache.SetCoworktreeSeam(seam)

	if _, err := cache.CreateWorktree(WorktreeParams{
		WorkspaceID: "ws-ct",
		RepoURL:     src,
		WorkDir:     t.TempDir(),
		AgentName:   "Agent",
		TaskID:      "01950000-0000-7000-8000-0000000000cc",
		SparsePaths: []string{"services/api/"},
	}); err != nil {
		t.Fatalf("CreateWorktree sparse: %v", err)
	}
	// Sparse stays stock: the shim must not have been invoked.
	marker := filepath.Join(shimDir, "shim-calls.log")
	if _, err := os.Stat(marker); err == nil {
		data, _ := os.ReadFile(marker)
		t.Fatalf("shim should not run for sparse checkout, got: %s", strings.TrimSpace(string(data)))
	}
}

// TestSetCoworktreeSeamNilIsOffSeam verifies a nil seam install is safe.
func TestSetCoworktreeSeamNilIsOffSeam(t *testing.T) {
	cache := New(t.TempDir(), testLogger())
	cache.SetCoworktreeSeam(nil)
	if cache.CoworktreeSeam() == nil {
		t.Fatal("CoworktreeSeam() returned nil after nil install")
	}
	if cache.CoworktreeSeam().Enabled() {
		t.Fatal("nil install should produce a disabled seam")
	}
}
