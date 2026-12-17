package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplySharedPnpmStoreEnv(t *testing.T) {
	env := map[string]string{"npm_config_store_dir": "/old/store", "OTHER": "keep"}
	applySharedPnpmStoreEnv(env, "/shared/pnpm-store")
	if got := env["npm_config_store_dir"]; got != "/shared/pnpm-store" {
		t.Fatalf("store override = %q, want /shared/pnpm-store", got)
	}
	if got := env["OTHER"]; got != "keep" {
		t.Fatalf("unrelated env changed: %q", got)
	}

	applySharedPnpmStoreEnv(nil, "/shared/pnpm-store") // nil map must not panic
	empty := map[string]string{}
	applySharedPnpmStoreEnv(empty, "")
	if _, ok := empty["npm_config_store_dir"]; ok {
		t.Fatal("empty store dir must not inject an env var")
	}
}

func TestApplySharedGoCacheEnv(t *testing.T) {
	env := map[string]string{
		"GOCACHE":    "/old/gocache",
		"GOMODCACHE": "/old/gomodcache",
		"GOTMPDIR":   "/old/gotmp",
		"OTHER":      "keep",
	}
	applySharedGoCacheEnv(env, "/shared/cache", "/task/tmp")
	if got := env["GOCACHE"]; got != filepath.Join("/shared/cache", "go-build") {
		t.Fatalf("GOCACHE = %q, want shared go-build", got)
	}
	if got := env["GOMODCACHE"]; got != filepath.Join("/shared/cache", "go-mod") {
		t.Fatalf("GOMODCACHE = %q, want shared go-mod", got)
	}
	if got := env["GOTMPDIR"]; got != "/task/tmp" {
		t.Fatalf("GOTMPDIR = %q, want task temp dir", got)
	}
	if got := env["OTHER"]; got != "keep" {
		t.Fatalf("unrelated env changed: %q", got)
	}

	// Without a shared cache root nothing is injected: opt-in only.
	off := map[string]string{"GOCACHE": "/agent/gocache", "GOTMPDIR": "/agent/gotmp"}
	applySharedGoCacheEnv(off, "", "/task/tmp")
	if off["GOCACHE"] != "/agent/gocache" || off["GOTMPDIR"] != "/agent/gotmp" {
		t.Fatalf("empty cache root must not inject: %v", off)
	}

	// A missing task temp dir leaves GOTMPDIR alone instead of setting an empty value.
	noTmp := map[string]string{"GOTMPDIR": "/agent/gotmp"}
	applySharedGoCacheEnv(noTmp, "/shared/cache", "")
	if noTmp["GOCACHE"] != filepath.Join("/shared/cache", "go-build") {
		t.Fatalf("GOCACHE = %q, want shared go-build", noTmp["GOCACHE"])
	}
	if noTmp["GOTMPDIR"] != "/agent/gotmp" {
		t.Fatalf("GOTMPDIR = %q, want unchanged /agent/gotmp", noTmp["GOTMPDIR"])
	}

	applySharedGoCacheEnv(nil, "/shared/cache", "/task/tmp") // nil map must not panic
}

func TestEnsureSharedGoCacheDirs(t *testing.T) {
	// Keep scratch under the repository workdir, never the system temp dir.
	base, err := os.MkdirTemp(".", "shared-go-cache-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	ensureSharedGoCacheDirs("", slog.Default()) // empty root is a no-op
	ensureSharedGoCacheDirs(base, slog.Default())
	for _, name := range []string{"go-build", "go-mod"} {
		info, err := os.Stat(filepath.Join(base, name))
		if err != nil {
			t.Fatalf("%s not created: %v", name, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", name)
		}
	}
}

func TestCollectDiskSizeClasses(t *testing.T) {
	// Keep scratch under the repository workdir, never the system temp dir.
	base, err := os.MkdirTemp(".", "disk-size-report-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })

	cacheRoot := filepath.Join(base, "cache")
	dirs := []string{
		filepath.Join(cacheRoot, "go-build"),
		filepath.Join(cacheRoot, "go-mod"),
		filepath.Join(cacheRoot, "pnpm-store"),
		filepath.Join(base, "workspaces", "ws1", "task1"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		payload := strings.Repeat("x", 1024)
		if err := os.WriteFile(filepath.Join(dir, "blob"), []byte(payload), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := New(Config{
		SharedCacheRoot:    cacheRoot,
		SharedPnpmStoreDir: filepath.Join(cacheRoot, "pnpm-store"),
		WorkspacesRoot:     filepath.Join(base, "workspaces"),
	}, slog.Default())

	got := d.collectDiskSizeClasses(context.Background())
	for name, value := range map[string]int64{
		"go_build": got.GoBuildCacheBytes,
		"go_mod":   got.GoModuleCacheBytes,
		"pnpm":     got.PnpmStoreBytes,
		"workdir":  got.WorkdirBytes,
	} {
		if value != 1024 {
			t.Errorf("%s bytes = %d, want 1024", name, value)
		}
	}
	if got.GeneratedAt.IsZero() {
		t.Error("generated_at not set")
	}
}
