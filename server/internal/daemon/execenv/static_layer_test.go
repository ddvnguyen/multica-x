package execenv

// M-668 S4: the static layer is only worth anything as a provider cache prefix
// if it is byte-identical across tasks, and it is only safe if the brief does
// not repeat it. These tests pin both halves, plus the off-switch and the
// write location (outside the workdir).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The layer takes no task context, so two different runs must render the same
// bytes. The assertion is on the rendered file rather than on the signature so
// a future refactor that threads ctx back in fails here.
func TestStaticLayerIsContextFree(t *testing.T) {
	t.Parallel()

	first := BuildStaticLayer(false)
	second := BuildStaticLayer(false)
	if first != second {
		t.Fatal("two renders of the static layer differ")
	}
	if first == "" {
		t.Fatal("static layer must not be empty")
	}
	if StaticLayerSHA256(false) != StaticLayerSHA256(false) {
		t.Fatal("sha256 is not stable")
	}
	// Desktop runs use a different header, so their layer must differ from a
	// server run's — otherwise the split is silently wrong on Desktop.
	if first == BuildStaticLayer(true) {
		t.Fatal("desktop and server layers must not be identical")
	}
}

// Everything the layer owns has to be in it, and the same text must be gone
// from the brief, or the run pays for it twice.
func TestStaticLayerMovesSectionsOutOfBrief(t *testing.T) {
	t.Parallel()

	ctx := TaskContextForEnv{
		IssueID:   "11111111-2222-3333-4444-555555555555",
		AgentName: "Test Agent",
	}
	without, _ := buildMetaSkillContentSlim("claude", ctx)

	ctx.StaticLayer = true
	split, _ := buildMetaSkillContentSlim("claude", ctx)

	layer := BuildStaticLayer(false)
	for _, marker := range []string{
		"# Multica Agent Runtime",
		"## Background Task Safety",
		"Always Use the `multica` CLI",
	} {
		if !strings.Contains(layer, marker) {
			t.Fatalf("static layer missing %q", marker)
		}
		if !strings.Contains(without, marker) {
			t.Fatalf("pre-S4 brief should still carry %q", marker)
		}
		if strings.Contains(split, marker) {
			t.Fatalf("split brief still repeats %q from the static layer", marker)
		}
	}

	// The per-task tail must survive the split: a subagent does not inherit
	// the appended system prompt, so the agent identity and the workflow have
	// to stay in CLAUDE.md.
	for _, marker := range []string{
		"## Agent Identity",
		"**You are: Test Agent**",
		"## Workflow",
	} {
		if !strings.Contains(split, marker) {
			t.Fatalf("split brief lost the per-task tail %q", marker)
		}
	}
}

func TestWriteStaticLayerLivesOutsideWorkdir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	workDir := filepath.Join(root, "workdir")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}

	path, err := WriteStaticLayer(root, false)
	if err != nil {
		t.Fatalf("WriteStaticLayer: %v", err)
	}
	if path != StaticLayerPath(root) {
		t.Fatalf("path = %q, want %q", path, StaticLayerPath(root))
	}
	if strings.HasPrefix(path, workDir+string(filepath.Separator)) {
		t.Fatalf("layer must live under the env root, not the workdir: %q", path)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read layer: %v", err)
	}
	if string(got) != BuildStaticLayer(false) {
		t.Fatal("written layer differs from the rendered one")
	}
	if entries, err := os.ReadDir(workDir); err != nil || len(entries) != 0 {
		t.Fatalf("write must not touch the workdir (entries=%d, err=%v)", len(entries), err)
	}
}

func TestStaticLayerProviderAndOffSwitch(t *testing.T) {
	// No t.Parallel: the off-switch case sets a process environment variable.
	if !StaticLayerProvider("claude") {
		t.Fatal("claude is the S4 provider")
	}
	for _, provider := range []string{"codex", "omp", "dsh", "codebuddy", ""} {
		if StaticLayerProvider(provider) {
			t.Fatalf("%q must keep the single-file brief", provider)
		}
	}

	t.Run("off switch", func(t *testing.T) {
		for _, value := range []string{"off", "OFF", " 0 ", "false", "disabled"} {
			t.Setenv("MULTICA_CLAUDE_STATIC_LAYER", value)
			if !StaticLayerDisabled() {
				t.Fatalf("%q must disable the split", value)
			}
		}
		for _, value := range []string{"", "on", "1", "true"} {
			t.Setenv("MULTICA_CLAUDE_STATIC_LAYER", value)
			if StaticLayerDisabled() {
				t.Fatalf("%q must keep the split enabled", value)
			}
		}
	})
}
