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
