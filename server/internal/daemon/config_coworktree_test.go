package daemon

import (
	"path/filepath"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/coworktree"
)

// TestLoadConfigCoworktreeFlag verifies the MULTICA_COWORKTREE flag resolves
// into Config.Coworktree exactly as the coworktree package documents: unset and
// unrecognised values are off (fail closed), "auto"/"on" enable the PATH lookup,
// and an absolute path pins that binary.
func TestLoadConfigCoworktreeFlag(t *testing.T) {
	stageFakeAgent(t)
	redirectTestHome(t, t.TempDir())
	t.Setenv("SHELL", filepath.Join(t.TempDir(), "missing-shell"))
	base := Overrides{ServerURL: "http://localhost:0", WorkspacesRoot: t.TempDir()}

	cases := []struct {
		name string
		raw  string
		want coworktree.Settings
	}{
		{"unset is off", "", coworktree.Settings{Mode: coworktree.ModeOff}},
		{"off", "off", coworktree.Settings{Mode: coworktree.ModeOff}},
		{"auto", "auto", coworktree.Settings{Mode: coworktree.ModeAuto}},
		{"on", "on", coworktree.Settings{Mode: coworktree.ModeAuto}},
		{"typo is off", "coworktree", coworktree.Settings{Mode: coworktree.ModeOff}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(coworktree.EnvVar, tc.raw)
			cfg, err := LoadConfig(base)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if cfg.Coworktree != tc.want {
				t.Fatalf("Coworktree = %+v, want %+v", cfg.Coworktree, tc.want)
			}
		})
	}

	t.Run("absolute path pins the binary", func(t *testing.T) {
		pinned := filepath.Join(t.TempDir(), "git-coworktree")
		t.Setenv(coworktree.EnvVar, pinned)
		cfg, err := LoadConfig(base)
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		if cfg.Coworktree.Mode != coworktree.ModePath {
			t.Fatalf("Mode = %d, want ModePath", cfg.Coworktree.Mode)
		}
		if cfg.Coworktree.BinaryPath != pinned {
			t.Fatalf("BinaryPath = %q, want %q", cfg.Coworktree.BinaryPath, pinned)
		}
	})
}
