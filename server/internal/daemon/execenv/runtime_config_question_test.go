package execenv

import (
	"strings"
	"testing"
)

const askQuestionSectionHeading = "### Asking for a decision"

func TestBriefTeachesAgentQuestionsOnlyWhenServerTakesThem(t *testing.T) {
	t.Parallel()
	issue := TaskContextForEnv{IssueID: "11111111-2222-3333-4444-555555555555", AgentID: "agent-1", AgentName: "Eve"}

	// MMX uses mmx_ask_plan (`## Asking a human`) as the single source of truth
	// for structured questions, so upstream's `### Asking for a decision` brief
	// block and command line stay gated off even when AgentQuestionsEnabled=true.
	for _, provider := range []string{"claude", "codex"} {
		for _, enabled := range []bool{false, true} {
			ctx := issue
			ctx.AgentQuestionsEnabled = enabled
			brief := buildMetaSkillContent(provider, ctx)
			if strings.Contains(brief, askQuestionCommandLine) || strings.Contains(brief, askQuestionSectionHeading) {
				t.Fatalf("%s enabled=%v: brief unexpectedly included upstream question-card guidance", provider, enabled)
			}
			if !strings.Contains(brief, "## Asking a human") {
				t.Errorf("%s enabled=%v: brief missing fork Asking a human section", provider, enabled)
			}
		}
	}
}

// In MMX, upstream question-card brief guidance stays gated off in favor of
// `## Asking a human`, so `## Output` keeps the comment-only attachment rule.
func TestBriefOutputDeliversFilesOnTheCardToo(t *testing.T) {
	t.Parallel()
	const commentOnly = "pass `--attachment <path>` to `multica issue comment add`"
	fileLine := func(brief string) string {
		_, output, _ := strings.Cut(brief, "\n## Output\n")
		_, line, _ := strings.Cut(output, "**Delivering files here:**")
		line, _, _ = strings.Cut(line, "\n")
		return line
	}
	for _, provider := range []string{"claude", "codex"} {
		for _, leader := range []bool{false, true} {
			for _, enabled := range []bool{false, true} {
				ctx := TaskContextForEnv{
					IssueID:               "11111111-2222-3333-4444-555555555555",
					AgentID:               "agent-1",
					AgentName:             "Eve",
					IsSquadLeader:         leader,
					AgentQuestionsEnabled: enabled,
				}
				if line := fileLine(buildMetaSkillContent(provider, ctx)); !strings.Contains(line, commentOnly) {
					t.Errorf("%s leader=%v enabled=%v: Output must send files with the comment, got %q", provider, leader, enabled, line)
				}
			}
		}
	}
}

func TestBriefKeepsAgentQuestionsToIssueTasks(t *testing.T) {
	t.Parallel()
	chat := TaskContextForEnv{ChatSessionID: "chat-1", AgentID: "agent-1", AgentName: "Eve", AgentQuestionsEnabled: true}
	if brief := buildMetaSkillContent("claude", chat); strings.Contains(brief, "multica issue question ask") {
		t.Fatal("chat brief must not teach issue questions")
	}
}

// The flag is server-wide, so a session's runs share it; with it on, the
// brief must still be byte-identical across the per-run trigger fields.
func TestBriefWithAgentQuestionsByteIdenticalAcrossTriggers(t *testing.T) {
	t.Parallel()
	base := TaskContextForEnv{
		IssueID:               "11111111-2222-3333-4444-555555555555",
		AgentID:               "agent-1",
		AgentName:             "Eve",
		AgentQuestionsEnabled: true,
	}
	want := buildMetaSkillContent("claude", base)
	commented := base
	commented.TriggerCommentID = "comment-1"
	commented.TriggerThreadID = "thread-1"
	if got := buildMetaSkillContent("claude", commented); got != want {
		t.Fatal("brief changed with the trigger comment")
	}
}
