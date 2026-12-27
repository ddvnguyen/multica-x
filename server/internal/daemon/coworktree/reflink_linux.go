//go:build linux

package coworktree

import (
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// probeReflink reports whether a regular file can be reflink-cloned inside
// dir, the directory a checkout will land in. It clones one small file with
// FICLONE — the same ioctl the daemon's worktreemat reflink copy uses — then
// removes both the probe file and its clone. EXDEV/EOPNOTSUPP/EINVAL/ENOSYS
// mean "no reflink here", a plain false rather than an error: the caller keeps
// stock git.
//
// The probe runs at most once per checkout parent directory; reflink support
// is a host capability that does not change during a daemon run.
func probeReflink(dir string) bool {
	probeDir, err := os.MkdirTemp(dir, ".coworktree-probe-*")
	if err != nil {
		return false
	}
	defer os.RemoveAll(probeDir)

	srcFile := filepath.Join(probeDir, "src")
	dstFile := filepath.Join(probeDir, "dst")
	if err := os.WriteFile(srcFile, []byte("multica coworktree reflink probe\n"), 0o600); err != nil {
		return false
	}

	in, err := os.Open(srcFile)
	if err != nil {
		return false
	}
	defer in.Close()
	out, err := os.OpenFile(dstFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	cloneErr := unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	closeErr := out.Close()
	_ = os.Remove(dstFile)
	if cloneErr != nil || closeErr != nil {
		return false
	}
	return true
}

// ReflinkSupported is the exported probe for diagnostics and tests.
func ReflinkSupported(dir string) bool { return probeReflink(dir) }

// sameDevice reports whether a and b exist on the same filesystem.
func sameDevice(a, b string) bool {
	var sa, sb syscall.Stat_t
	return syscall.Stat(a, &sa) == nil && syscall.Stat(b, &sb) == nil && sa.Dev == sb.Dev
}
