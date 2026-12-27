//go:build !linux

package coworktree

// probeReflink reports whether a regular file can be reflink-cloned inside
// dir. Only Linux has a probe this daemon trusts (FICLONE); elsewhere the seam
// stays on stock git, which always works.
func probeReflink(dir string) bool { return false }

// sameDevice is only needed where the shim runs, which is Linux.
func sameDevice(a, b string) bool { return false }

// ReflinkSupported is the exported probe for diagnostics and tests.
func ReflinkSupported(dir string) bool { return probeReflink(dir) }
