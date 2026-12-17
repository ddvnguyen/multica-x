package execenv

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/coworktree"
)

// writeRecordingShim writes an executable "git-coworktree" shim that appends its
// invocation to a marker file and exits with the given code. It does NOT create
// the checkout, so the seam must fall back to stock for a real result.
func writeRecordingShim(t *testing.T, dir string, exitCode int) string {
	t.Helper()
	marker := filepath.Join(dir, "shim-calls.log")
	body := "#!/bin/sh\n" +
		"echo \"$@\" >> " + marker + "\n" +
		"exit " + shimExitCode(exitCode) + "\n"
	path := filepath.Join(dir, "git-coworktree")
	writeTestExecutable(t, path, []byte(body))
	return path
}

func shimExitCode(n int) string {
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

// TestPrepareLocalWorktreeCoworktreeFlagOffUsesStock verifies the default (no
// seam) keeps the stock path and produces a working checkout. This is the
// zero-behaviour-change guarantee for the local-directory path.
func TestPrepareLocalWorktreeCoworktreeFlagOffUsesStock(t *testing.T) {
	repo := newTestRepo(t)
	wt := prepareForTest(t, repo)
	if wt == nil {
		t.Fatal("nil worktree")
	}
	if wt.Path == "" {
		t.Fatal("empty worktree path")
	}
}

// TestPrepareLocalWorktreeCoworktreeShimFailureFallsBackToStock verifies that
// when a seam is installed but the shim fails, PrepareLocalWorktree still
// succeeds via the stock worktree add, and the shim was actually invoked.
func TestPrepareLocalWorktreeCoworktreeShimFailureFallsBackToStock(t *testing.T) {
	repo := newTestRepo(t)
	shimDir := t.TempDir()
	shim := writeRecordingShim(t, shimDir, 3)
	seam := coworktree.NewSeam(coworktree.Settings{Mode: coworktree.ModePath, BinaryPath: shim}, nil).
		WithReflinkProbe(func(string) bool { return true })

	wt, err := PrepareLocalWorktree(LocalWorktreeParams{
		LocalPath:      repo,
		EnvRoot:        t.TempDir(),
		AgentName:      "J",
		TaskID:         "11112222-3333-4444-5555-666677779999",
		CoworktreeSeam: seam,
	}, worktreeTestLogger())
	if err != nil {
		t.Fatalf("PrepareLocalWorktree after shim failure: %v", err)
	}
	if wt == nil || wt.Path == "" {
		t.Fatal("nil or empty worktree")
	}
	// The shim must have been invoked (and failed), proving the seam ran.
	marker := filepath.Join(shimDir, "shim-calls.log")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("shim was not invoked: %v", err)
	}
}

// TestPrepareLocalWorktreeCoworktreeNilSeamIsStock verifies a nil seam in the
// params is safe and keeps the stock path.
func TestPrepareLocalWorktreeCoworktreeNilSeamIsStock(t *testing.T) {
	repo := newTestRepo(t)
	wt, err := PrepareLocalWorktree(LocalWorktreeParams{
		LocalPath:      repo,
		EnvRoot:        t.TempDir(),
		AgentName:      "J",
		TaskID:         "11112222-3333-4444-5555-66667777aaaa",
		CoworktreeSeam: nil,
	}, worktreeTestLogger())
	if err != nil {
		t.Fatalf("PrepareLocalWorktree with nil seam: %v", err)
	}
	if wt == nil || wt.Path == "" {
		t.Fatal("nil or empty worktree")
	}
}
