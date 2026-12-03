package execenv

// M-668 S4: the static layer is only worth anything as a provider cache prefix
// if it is byte-identical across tasks, and it is only safe if the brief does
// not repeat it. These tests pin both halves, plus the off-switch and the
// write location (outside the workdir).
//
// The Architect review of #424 (2026-12-03) found the first cut too small: it
// carried 3 KB, and 29-32 KB of the 32 KB CLAUDE.md it compared was already
// identical across workdirs. So the layer now holds every workspace-static
// section, and the identity below is about the INPUT subset rather than the
// size of the header trio: the two contexts differ in every per-agent and
// per-issue field, and must still render one layer.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// perTaskContext is a full task context whose per-agent, per-issue and
// per-run fields must never reach the layer. Only WorkspaceContext,
// DocsEnabled and the workspace status catalog are shared between the two.
func perTaskContext() (first, second TaskContextForEnv) {
	first = TaskContextForEnv{
		IssueID:           "11111111-2222-3333-4444-555555555555",
		TriggerCommentID:  "trigger-1",
		AgentID:           "agent-1",
		AgentName:         "Test Agent",
		AgentInstructions: "Do the first agent's work.",
		Repos: []RepoContextForEnv{{
			URL:         "https://github.com/example/one",
			Description: "the first agent's repo",
		}},
		ProjectID:                        "project-1",
		ProjectTitle:                     "First project",
		ProjectDescription:               "First project description.",
		AgentSkills:                      []SkillContextForEnv{{Name: "first-skill"}},
		WorkspaceContext:                 "Shared workspace rules.",
		DocsEnabled:                      true,
		IsFreebuffDesktop:                false,
		HasProjectWorkflow:               false,
		RequestingUserName:               "First Human",
		RequestingUserProfileDescription: "First human's profile.",
	}
	second = TaskContextForEnv{
		IssueID:           "99999999-8888-7777-6666-555555555555",
		TriggerCommentID:  "trigger-2",
		AgentID:           "agent-2",
		AgentName:         "Other Agent",
		AgentInstructions: "Do the second agent's work.",
		Repos: []RepoContextForEnv{{
			URL:         "https://github.com/example/two",
			Description: "the second agent's repo",
		}},
		ProjectID:          "project-2",
		ProjectTitle:       "Second project",
		ProjectDescription: "Second project description.",
		AgentSkills:        []SkillContextForEnv{{Name: "second-skill"}},
		WorkspaceContext:   "Shared workspace rules.",
		DocsEnabled:        true,
		IsFreebuffDesktop:  false,
		// A project workflow changes the per-issue status contract; the
		// layer must not follow it, or two issues of one agent would
		// render two different prefixes.
		HasProjectWorkflow: true,
		RequestingUserName: "Second Human",
	}
	second.StaticLayer = true
	return first, second
}

// The layer takes no task context, so two different runs must render the same
// bytes. The assertion is on the rendered file rather than on the signature so
// a future refactor that threads ctx back in fails here.
func TestStaticLayerIsContextFree(t *testing.T) {
	t.Parallel()

	first, second := perTaskContext()
	firstLayer := BuildStaticLayer(StaticLayerInputForTask(first))
	secondLayer := BuildStaticLayer(StaticLayerInputForTask(second))
	if firstLayer != secondLayer {
		t.Fatalf("two agents' layers differ — per-task state leaked into the layer.\n%s", firstBriefDiff(firstLayer, secondLayer))
	}
	if firstLayer == "" {
		t.Fatal("static layer must not be empty")
	}
	if StaticLayerSHA256(StaticLayerInputForTask(first)) != StaticLayerSHA256(StaticLayerInputForTask(second)) {
		t.Fatal("sha256 differs for the same workspace-static input")
	}

	// The layer still tracks the workspace-static fields, or the split would
	// silently drop them.
	changed := StaticLayerInputForTask(first)
	changed.workspaceContext = "Different workspace rules."
	if BuildStaticLayer(changed) == firstLayer {
		t.Fatal("workspace context must change the layer")
	}
	changed = StaticLayerInputForTask(first)
	changed.docsEnabled = false
	if BuildStaticLayer(changed) == firstLayer {
		t.Fatal("the docs flag must change the layer")
	}

	// Desktop runs use a different header, so their layer must differ from a
	// server run's — otherwise the split is silently wrong on Desktop.
	desktop := StaticLayerInputForTask(first)
	desktop.desktop = true
	if firstLayer == BuildStaticLayer(desktop) {
		t.Fatal("desktop and server layers must not be identical")
	}
}

// Everything the layer owns has to be in it, and the same text must be gone
// from the brief, or the run pays for it twice.
func TestStaticLayerMovesSectionsOutOfBrief(t *testing.T) {
	t.Parallel()

	ctx := TaskContextForEnv{
		IssueID:          "11111111-2222-3333-4444-555555555555",
		AgentName:        "Test Agent",
		WorkspaceContext: "Shared workspace rules.",
		DocsEnabled:      true,
	}
	without, _ := buildMetaSkillContentSlim("claude", ctx)

	ctx.StaticLayer = true
	split, _ := buildMetaSkillContentSlim("claude", ctx)

	layer := BuildStaticLayer(StaticLayerInputForTask(ctx))
	for _, marker := range []string{
		"# Multica Agent Runtime",
		"## Background Task Safety",
		"## Workspace Context",
		"Shared workspace rules.",
		"## Available Commands",
		"## Issue Body Formatting",
		"## Comment Formatting",
		"## Mentions",
		"**Post at most ONE comment per run",
		"Always Use the `multica` CLI",
	} {
		if !strings.Contains(layer, marker) {
			t.Fatalf("static layer missing %q", marker)
		}
		if !strings.Contains(without, marker) {
			t.Fatalf("pre-S4 brief should still carry %q", marker)
		}
	}
	// The brief keeps one deliberate cross-reference (`assemble other calls
	// from \`## Available Commands\``), so the repetition check is on the
	// heading at the start of a line, never on the bare name.
	for _, heading := range []string{
		"# Multica Agent Runtime",
		"## Background Task Safety",
		"## Workspace Context",
		"## Available Commands",
		"## Issue Body Formatting",
		"## Comment Formatting",
		"## Mentions",
	} {
		if strings.Contains(split, "\n"+heading+"\n") {
			t.Fatalf("split brief still repeats the %q section from the static layer", heading)
		}
	}

	// The per-task tail must survive the split: a subagent does not inherit
	// the appended system prompt, so the agent identity, the workflow, the
	// per-agent final-results rule and the attachment pointer stay in
	// CLAUDE.md.
	for _, marker := range []string{
		"## Agent Identity",
		"**You are: Test Agent**",
		"## Workflow",
		"## Final results",
		"## Attachments",
	} {
		if !strings.Contains(split, marker) {
			t.Fatalf("split brief lost the per-task tail %q", marker)
		}
	}
}

// A subagent reads CLAUDE.md but not the appended system prompt, so the hard
// safety rules the layer now carries must be repeated where it can see them
// (Architect review fix 2).
func TestStaticLayerKeepsSubagentSafetyInBrief(t *testing.T) {
	t.Parallel()

	ctx := TaskContextForEnv{
		IssueID:          "11111111-2222-3333-4444-555555555555",
		AgentName:        "Test Agent",
		StaticLayer:      true,
		WorkspaceContext: "Shared workspace rules.",
	}
	out, _ := buildMetaSkillContentSlim("claude", ctx)

	for _, want := range []string{
		"## Subagent safety",
		"never use `/tmp`",
		"native `ask` tool",
		"never set an issue `done`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("split brief missing subagent safety rule %q\n---\n%s", want, out)
		}
	}
}

// The layer must not follow a per-issue project workflow: one agent's two
// issues can differ in whether they carry one (Architect review fix 1).
func TestStaticLayerIgnoresProjectWorkflow(t *testing.T) {
	t.Parallel()

	base := TaskContextForEnv{
		IssueID:          "11111111-2222-3333-4444-555555555555",
		AgentName:        "Test Agent",
		WorkspaceContext: "Shared workspace rules.",
	}
	withoutWorkflow := BuildStaticLayer(StaticLayerInputForTask(base))
	base.HasProjectWorkflow = true
	if withWorkflow := BuildStaticLayer(StaticLayerInputForTask(base)); withWorkflow != withoutWorkflow {
		t.Fatalf("the layer follows a per-issue project workflow.\n%s", firstBriefDiff(withoutWorkflow, withWorkflow))
	}
}

func TestWriteStaticLayerLivesOutsideWorkdir(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	workDir := filepath.Join(root, "workdir")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir workdir: %v", err)
	}
	input := StaticLayerInputForTask(TaskContextForEnv{
		IssueID:          "11111111-2222-3333-4444-555555555555",
		WorkspaceContext: "Shared workspace rules.",
	})

	path, err := WriteStaticLayer(root, input)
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
	if string(got) != BuildStaticLayer(input) {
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
