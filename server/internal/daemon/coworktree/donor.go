package coworktree

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The shim clones files from a "donor" worktree: the one it runs in, else one
// it picks from git's list. Run in a bare repository it takes a listed
// worktree without looking at its filesystem, and when that one is on another
// disk the first clone fails and it silently writes a plain checkout (M-1206).
// So for a bare repository the seam picks the donor itself and runs the shim
// there.

// donorFor returns the most recently used linked worktree of the bare
// repository gitRoot that is on the same filesystem as worktreePath's parent.
func (s *Seam) donorFor(gitRoot, worktreePath string, addArgs []string) (string, bool) {
	// HEAD means something else inside a donor than in the repository.
	if n := len(addArgs); n == 0 || strings.HasPrefix(addArgs[n-1], "HEAD") {
		return "", false
	}
	// A repository with a .git entry is itself the donor.
	if _, err := os.Lstat(filepath.Join(gitRoot, ".git")); err == nil {
		return "", false
	}
	entries, err := os.ReadDir(filepath.Join(gitRoot, "worktrees"))
	if err != nil {
		return "", false
	}
	type donor struct {
		dir  string
		used time.Time
	}
	var donors []donor
	for _, e := range entries {
		admin := filepath.Join(gitRoot, "worktrees", e.Name())
		dir, ok := worktreeRegistrationOwner(admin)
		if !ok || samePath(dir, worktreePath) || !s.sameDevice(dir, filepath.Dir(worktreePath)) {
			continue
		}
		// A sparse donor would hand its sparse patterns to the new worktree.
		if _, err := os.Stat(filepath.Join(admin, "info", "sparse-checkout")); err == nil {
			continue
		}
		index, err := os.Stat(filepath.Join(admin, "index"))
		if err != nil {
			continue
		}
		if owner, ok := worktreeAdminDir(dir); !ok || !samePath(owner, admin) {
			continue
		}
		donors = append(donors, donor{dir, index.ModTime()})
	}
	if len(donors) == 0 {
		return "", false
	}
	sort.Slice(donors, func(i, j int) bool { return donors[i].used.After(donors[j].used) })
	return donors[0].dir, true
}

// resetWorktreeConfig replaces the config.worktree that "git worktree add"
// copied from the donor with the repository's own, so no donor setting (such
// as a commit identity) reaches the new worktree.
func resetWorktreeConfig(gitRoot, worktreePath string) error {
	admin, ok := worktreeAdminDir(worktreePath)
	if !ok {
		return nil
	}
	target := filepath.Join(admin, "config.worktree")
	data, err := os.ReadFile(filepath.Join(gitRoot, "config.worktree"))
	if os.IsNotExist(err) {
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(target, data, 0o644); err != nil {
		return err
	}
	// git drops these two when it copies the file itself.
	for _, key := range []string{"core.bare", "core.worktree"} {
		// Exit status 5 means the key is not set.
		var exit *exec.ExitError
		err := exec.Command("git", "config", "--file", target, "--unset-all", key).Run()
		if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 5) {
			return err
		}
	}
	return nil
}
