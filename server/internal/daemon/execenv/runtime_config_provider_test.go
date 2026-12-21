package execenv

import (
	"strings"
	"testing"
)

func TestAskPlanRuleForProviderOpenCode(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeAskPlanRuleForProvider(&b, kindIssue, "opencode")
	out := b.String()
	if !strings.Contains(out, "await tools.multica.ask") {
		t.Errorf("opencode wording missing tools.multica.ask: %s", out)
	}
	if !strings.Contains(out, "tools.multica.plan") {
		t.Errorf("opencode wording missing tools.multica.plan: %s", out)
	}
	if !strings.Contains(out, `search({namespace:"multica"})`) {
		t.Errorf("opencode wording missing schema discovery hint: %s", out)
	}
	if strings.Contains(out, "mcp__multica__ask") {
		t.Errorf("opencode wording incorrectly names dsh tool id: %s", out)
	}
}

func TestAskPlanRuleForProviderDSH(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeAskPlanRuleForProvider(&b, kindIssue, "dsh")
	out := b.String()
	if !strings.Contains(out, "mcp__multica__ask") {
		t.Errorf("dsh wording missing mcp__multica__ask: %s", out)
	}
	if !strings.Contains(out, "mcp__multica__plan") {
		t.Errorf("dsh wording missing mcp__multica__plan: %s", out)
	}
	if strings.Contains(out, "await tools.multica.ask") {
		t.Errorf("dsh wording incorrectly names opencode code-mode pattern: %s", out)
	}
}

func TestAskPlanRuleForProviderDefault(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeAskPlanRuleForProvider(&b, kindIssue, "claude")
	out := b.String()
	if !strings.Contains(out, "call the native `ask` tool") {
		t.Errorf("default wording missing native ask reference: %s", out)
	}
	if strings.Contains(out, "tools.multica.ask") {
		t.Errorf("default wording incorrectly names opencode code-mode pattern: %s", out)
	}
	if strings.Contains(out, "mcp__multica__ask") {
		t.Errorf("default wording incorrectly names dsh tool id: %s", out)
	}
}

// M-1080: runtimes without MCP get the CLI question shim in both the
// unsupported-provider branch and the generic fallback; MCP-capable branches
// stay focused on the native tools.
func TestAskPlanRuleCLIFallback(t *testing.T) {
	t.Parallel()
	const cliHint = "multica issue question ask <issue-id> --file <questions.json>"
	for _, provider := range []string{"freebuff", "claude"} {
		var b strings.Builder
		writeAskPlanRuleForProvider(&b, kindIssue, provider)
		out := b.String()
		if !strings.Contains(out, cliHint) {
			t.Errorf("%s: missing CLI fallback: %s", provider, out)
		}
		if !strings.Contains(out, "post ONE comment that names the missing tool") {
			t.Errorf("%s: lost the no-tools no-free-text fallback", provider)
		}
	}
	for _, provider := range []string{"opencode", "dsh"} {
		var b strings.Builder
		writeAskPlanRuleForProvider(&b, kindIssue, provider)
		if strings.Contains(b.String(), cliHint) {
			t.Errorf("%s: MCP-capable branch should not teach the CLI shim", provider)
		}
	}
}

func TestMemoryNudgeForProviderOpenCode(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeMemoryNudgeForProvider(&b, kindIssue, TaskContextForEnv{IssueID: "test-issue"}, "opencode")
	out := b.String()
	if !strings.Contains(out, "tools.moct.memory_note") {
		t.Errorf("opencode wording missing tools.moct.memory_note: %s", out)
	}
	if !strings.Contains(out, "execute") {
		t.Errorf("opencode wording missing execute context: %s", out)
	}
	if !strings.Contains(out, `search({namespace:"moct"})`) {
		t.Errorf("opencode memory wording missing schema discovery hint: %s", out)
	}
	if strings.Contains(out, "mcp__moct__memory_note") {
		t.Errorf("opencode wording incorrectly names dsh tool id: %s", out)
	}
}

func TestMemoryNudgeForProviderDSH(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeMemoryNudgeForProvider(&b, kindIssue, TaskContextForEnv{IssueID: "test-issue"}, "dsh")
	out := b.String()
	if !strings.Contains(out, "mcp__moct__memory_note") {
		t.Errorf("dsh wording missing mcp__moct__memory_note: %s", out)
	}
	if strings.Contains(out, "tools.moct.memory_note") {
		t.Errorf("dsh wording incorrectly names opencode code-mode pattern: %s", out)
	}
	if strings.Contains(out, "execute") {
		t.Errorf("dsh wording incorrectly references opencode execute tool: %s", out)
	}
}

func TestMemoryNudgeForProviderDefault(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	writeMemoryNudgeForProvider(&b, kindIssue, TaskContextForEnv{IssueID: "test-issue"}, "claude")
	out := b.String()
	if !strings.Contains(out, "`memory_note`") {
		t.Errorf("default wording missing memory_note reference: %s", out)
	}
	if strings.Contains(out, "tools.moct.memory_note") {
		t.Errorf("default wording incorrectly names opencode code-mode pattern: %s", out)
	}
	if strings.Contains(out, "mcp__moct__memory_note") {
		t.Errorf("default wording incorrectly names dsh tool id: %s", out)
	}
}
