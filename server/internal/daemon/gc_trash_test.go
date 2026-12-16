package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// chmodGoModCacheLayout simulates a Go module cache: files 0444, dirs 0555.
// When includeRoot is false the top-level root keeps its writable mode so the
// tree can still be staged via atomic rename (the production layout).
func chmodGoModCacheLayout(t *testing.T, root string, includeRoot bool) {
	t.Helper()
	if err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !includeRoot && p == root {
			return nil
		}
		if info.IsDir() {
			if chmodErr := os.Chmod(p, 0o555); chmodErr != nil {
				t.Fatalf("chmod dir %s: %v", p, chmodErr)
			}
		} else {
			if chmodErr := os.Chmod(p, 0o444); chmodErr != nil {
				t.Fatalf("chmod file %s: %v", p, chmodErr)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTrashDrainsReadOnlyGoModCache reproduces M-950: a task directory holding
// a read-only Go module cache must still be fully reclaimed through the
// two-phase trash path (Enqueue rename + DrainOnce sweep).
func TestTrashDrainsReadOnlyGoModCache(t *testing.T) {
	wsRoot := t.TempDir()
	tm := newTrashManager(wsRoot, slog.Default())

	target := filepath.Join(wsRoot, "ws-a", "task-modcache")
	modDir := filepath.Join(target, "pkg", "mod", "example.com", "lib@v1.0.0")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "code.go"), []byte("package lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chmodGoModCacheLayout(t, target, false)

	queued, err := tm.Enqueue(target)
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}
	if !queued {
		t.Fatalf("expected same-volume Enqueue to stage read-only-nested tree asynchronously")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("expected target path immediately gone after Enqueue, err=%v", err)
	}

	removed, failed := tm.DrainOnce(context.Background())
	if removed != 1 || failed != 0 {
		t.Fatalf("DrainOnce = (%d, %d), want (1, 0)", removed, failed)
	}
	if count, _ := tm.Stats(); count != 0 {
		t.Fatalf("expected 0 trash entries after drain, got %d", count)
	}
}

// TestRemoveTreeLinkSafeReadOnlyTree covers the synchronous fallback path:
// even a fully read-only tree (including its root, where even rename fails)
// must be removed.
func TestRemoveTreeLinkSafeReadOnlyTree(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "task-readonly-root")
	modDir := filepath.Join(target, "pkg", "mod")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "code.go"), []byte("package lib\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	chmodGoModCacheLayout(t, target, true)

	if err := removeTreeLinkSafe(target); err != nil {
		t.Fatalf("removeTreeLinkSafe on read-only tree failed: %v", err)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("expected read-only tree removed, err=%v", err)
	}
}

// TestTrashSweepFailuresAreWarnVisible ensures a failed or stalled sweep is
// visible at WARN level instead of failing silently (M-950 acceptance 3).
func TestTrashSweepFailuresAreWarnVisible(t *testing.T) {
	t.Run("nonDirectoryTrashRoot", func(t *testing.T) {
		wsRoot := t.TempDir()
		var buf bytes.Buffer
		tm := newTrashManager(wsRoot, slog.New(slog.NewTextHandler(&buf, nil)))
		if err := os.WriteFile(tm.trashDir(), []byte("not-a-dir"), 0o644); err != nil {
			t.Fatal(err)
		}
		if removed, failed := tm.DrainOnce(context.Background()); removed != 0 || failed != 0 {
			t.Fatalf("DrainOnce = (%d, %d), want (0, 0)", removed, failed)
		}
		if !strings.Contains(buf.String(), "refusing to sweep") {
			t.Fatalf("expected WARN refusing to sweep, got logs: %q", buf.String())
		}
	})

	t.Run("interruptedSweep", func(t *testing.T) {
		wsRoot := t.TempDir()
		var buf bytes.Buffer
		tm := newTrashManager(wsRoot, slog.New(slog.NewTextHandler(&buf, nil)))
		leftover := filepath.Join(tm.trashDir(), gcTrashEntryPrefix+"stalled-entry")
		if err := os.MkdirAll(leftover, 0o755); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		tm.DrainOnce(ctx)
		if !strings.Contains(buf.String(), "interrupted") {
			t.Fatalf("expected WARN sweep interrupted, got logs: %q", buf.String())
		}
	})
}

// TestTrashStartDrainsCrashLeftovers proves the background sweeper performs
// the crash-recovery sweep on Start (M-950 root cause: Start was never
// launched, so staged entries sat in .gc-trash indefinitely).
func TestTrashStartDrainsCrashLeftovers(t *testing.T) {
	wsRoot := t.TempDir()
	tm := newTrashManager(wsRoot, slog.Default())

	leftover := filepath.Join(tm.trashDir(), gcTrashEntryPrefix+"crash-leftover")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "data.bin"), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go tm.Start(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Lstat(leftover); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected Start to drain crash leftover within 5s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
