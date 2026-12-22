package execenv

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M-1071: the tiered-loading cap is enforced upstream by the claim-time
// preload filter, so this test pins the downstream contract: a ten-skill
// preload set must materialize cleanly into Pi's explicit --skill discovery
// dir, with one path per skill and no partial writes. Deferred skills never
// reach this dir; they stay reachable through the read-only catalog instead.
func TestPreparePiSkills_TenPreloadSkills(t *testing.T) {
	t.Parallel()
	names := []string{
		"mmx", "mmx-lifecycle", "mmx-pr-delivery", "planning-gate", "implement",
		"diagnose-problem", "tdd", "pr", "code-review", "mmx-tier-failover",
	}
	task := TaskContextForEnv{IssueID: "pi-preload-cap"}
	for _, name := range names {
		task.AgentSkills = append(task.AgentSkills, SkillContextForEnv{
			Name:    name,
			Content: fmt.Sprintf("# %s\nManaged preload skill.", name),
		})
	}
	env, err := Prepare(PrepareParams{
		WorkspacesRoot: t.TempDir(), WorkspaceID: "ws-pi-preload",
		TaskID: "a1b2c3d4-e5f6-7890-abcd-ef1234567891", Provider: "pi", Task: task,
	}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup(true)

	skillsDir := filepath.Join(env.WorkDir, ".pi", "skills")
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		t.Fatalf("read .pi/skills: %v", err)
	}
	if len(entries) != len(names) {
		t.Fatalf(".pi/skills has %d entries, want %d preloaded skills", len(entries), len(names))
	}
	if len(env.PiSkillPaths) != len(names) {
		t.Fatalf("PiSkillPaths has %d paths, want %d", len(env.PiSkillPaths), len(names))
	}
	for _, name := range names {
		path := filepath.Join(skillsDir, name, "SKILL.md")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("preloaded skill %q missing: %v", name, err)
		}
		wantBody := fmt.Sprintf("# %s\nManaged preload skill.", name)
		if !strings.Contains(string(data), wantBody) || !strings.Contains(string(data), "name: "+name) {
			t.Fatalf("preloaded skill %q body = %q, want frontmatter + %q", name, data, wantBody)
		}
	}
	visible := modelVisibleSkills(ApplyPreparedSkillNames(task, env.PreparedSkillNames).AgentSkills)
	if len(visible) != len(names) {
		t.Fatalf("brief shows %d skills, want %d", len(visible), len(names))
	}
}
