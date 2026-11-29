package execenv

import (
	"strings"
	"testing"
)

// M-659: runtimes that cannot carry MCP servers get the blocked + one-comment
// fallback in the brief instead of instructions to call tools they lack, and
// no memory_note nudge (the `moct` tools are absent from their tool list).
func TestBriefMcpFallbackForUnsupportedRuntime(t *testing.T) {
	t.Parallel()

	ctx := TaskContextForEnv{IssueID: "issue-1"}
	freebuff := buildMetaSkillContent("freebuff", ctx)
	if strings.Contains(freebuff, "Persist durable lessons with the `moct` MCP tool `memory_note`") {
		t.Error("freebuff brief must not carry the memory nudge: no moct tools in its tool list")
	}
	if !strings.Contains(freebuff, "This runtime cannot carry the native `ask` / `plan` tools") {
		t.Error("freebuff brief must name the missing ask/plan tools")
	}
	if !strings.Contains(freebuff, "shared user config") {
		t.Error("freebuff brief must name the reason (shared user config)")
	}
	if !strings.Contains(freebuff, "post ONE comment that names the missing tool") {
		t.Error("freebuff brief must keep the blocked + one-comment fallback")
	}

	claude := buildMetaSkillContent("claude", ctx)
	if strings.Contains(claude, "This runtime cannot carry the native") {
		t.Error("claude brief must not carry the unsupported fallback")
	}
	if !strings.Contains(claude, "Persist durable lessons with the `moct` MCP tool `memory_note`") {
		t.Error("claude brief must keep the memory nudge")
	}

	antigravity := buildMetaSkillContent("antigravity", ctx)
	if strings.Contains(antigravity, "This runtime cannot carry the native") {
		t.Error("antigravity brief must not carry the unsupported fallback: the workspace plugin delivers its tools")
	}
	if !strings.Contains(antigravity, "Persist durable lessons with the `moct` MCP tool `memory_note`") {
		t.Error("antigravity brief must keep the memory nudge")
	}
}
