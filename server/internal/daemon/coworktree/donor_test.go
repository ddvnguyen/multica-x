package coworktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// register fakes one linked worktree of the bare repository repo.
func register(t *testing.T, repo, root, name string, used time.Time) string {
	t.Helper()
	dir := filepath.Join(root, name)
	admin := filepath.Join(repo, "worktrees", name)
	for path, data := range map[string]string{
		filepath.Join(dir, ".git"):     "gitdir: " + admin + "\n",
		filepath.Join(admin, "gitdir"): filepath.Join(dir, ".git") + "\n",
		filepath.Join(admin, "index"):  "",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(admin, "index"), used, used); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSeamRunsShimInDonorOnSameFilesystem(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo.git")
	now := time.Now()
	register(t, repo, root, "old", now.Add(-time.Hour))
	want := register(t, repo, root, "recent", now.Add(-time.Minute))
	offDisk := register(t, repo, root, "off-disk", now)

	bin := writeFakeBinary(t, root, "#!/bin/sh\nexit 0\n")
	runner := &recordingRunner{}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, runner.fn()).
		WithReflinkProbe(func(string) bool { return true })
	seam.sameDevice = func(a, _ string) bool { return a != offDisk }

	wtPath := filepath.Join(root, "wt")
	add := func(baseRef string) {
		t.Helper()
		if _, err := seam.Add(context.Background(), repo, wtPath, []string{"-b", "x", wtPath, baseRef}, nil, func() error { return nil }); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}

	add("origin/main")
	if runner.dirSeen != want {
		t.Fatalf("runner dir = %q, want donor %q", runner.dirSeen, want)
	}
	// HEAD would resolve to the donor's HEAD, so it stays in the repository.
	add("HEAD")
	if runner.dirSeen != repo {
		t.Fatalf("runner dir = %q, want repository %q", runner.dirSeen, repo)
	}
}

func TestResetWorktreeConfigDropsDonorSettings(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo.git")
	wt := register(t, repo, root, "wt", time.Now())
	target := filepath.Join(repo, "worktrees", "wt", "config.worktree")
	if err := os.WriteFile(target, []byte("[user]\n\temail = donor@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := resetWorktreeConfig(repo, wt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("donor config.worktree survived: %v", err)
	}
}
