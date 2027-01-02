package handler

import (
	"context"
	"fmt"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// Comment-trigger routing gates (M-756 gap 1): a Role — subtype `role`, no
// runtime_id — is a valid trigger target whenever the agent-role flag is on.
// Before M-756 every gate required agent.RuntimeID.Valid, so Roles were
// silently dropped from reply/continuation/fallback routing while the mention
// path (service.AgentReadiness exemption) already accepted them.

// setupRoleTriggerIssue creates a non-triage issue assigned to the Role.
func setupRoleTriggerIssue(t *testing.T, roleID string) string {
	t.Helper()
	return dbfx.Issue(t, roleTestName("m756-role-trigger"), testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   roleID,
	})
}

func completeQueuedCommentTriggerTasks(t *testing.T, issueID, agentID string) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		UPDATE agent_task_queue SET status = 'completed', completed_at = now()
		WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued'
	`, issueID, agentID); err != nil {
		t.Fatalf("complete queued tasks: %v", err)
	}
}

// TestCommentTrigger_ReplyToRoleCommentRoutesToRole covers
// routeReplyToParentAuthor: a member reply to a Role-authored comment must
// trigger the Role (thread_parent), even though the Role has no runtime.
func TestCommentTrigger_ReplyToRoleCommentRoutesToRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	roleID := dbfx.Agent(t, roleTestName("m756-role-reply"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, roleID)

	parentID := dbfx.Comment(t, issueID, "role status update", testutil.Cols{
		"author_type": "agent",
		"author_id":   roleID,
	})
	parentIDStr := parentID

	preview := previewCommentTriggersForTest(t, issueID, CommentTriggerPreviewRequest{
		Content:  "thanks, keep going",
		ParentID: &parentIDStr,
	})
	requirePreviewAgents(t, preview, roleID)
	if preview.Agents[0].Source != string(commentTriggerSourceThreadParent) {
		t.Fatalf("reply preview source = %q, want %q", preview.Agents[0].Source, commentTriggerSourceThreadParent)
	}

	postCommentForTriggerPreviewTest(t, issueID, map[string]any{
		"content":   "thanks, keep going",
		"parent_id": parentID,
	})
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 1 {
		t.Fatalf("queued reply tasks = %d, want 1", got)
	}
}

// TestCommentTrigger_MemberThreadContinuationRoutesToRole covers
// routeConversationContinuationToAgent: after a root comment established the
// Role as the thread owner, a member follow-up continues the conversation on
// the Role (conversation_continuation source).
func TestCommentTrigger_MemberThreadContinuationRoutesToRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	roleID := dbfx.Agent(t, roleTestName("m756-role-cont"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, roleID)

	// Establish ownership: a root comment mentioning the Role queues a task
	// with trigger_comment_id = root; ListConversationRootOwners then returns
	// the Role for follow-ups on that root.
	content := fmt.Sprintf("[@Role](mention://agent/%s) start this thread", roleID)
	rootID := postCommentForTriggerPreviewTest(t, issueID, map[string]any{"content": content})
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 1 {
		t.Fatalf("root mention queued tasks = %d, want 1", got)
	}
	completeQueuedCommentTriggerTasks(t, issueID, roleID)

	// The follow-up reply has no explicit mention: routeConversationOwnersForRoot
	// must list the Role as root owner and continue the conversation on it.
	replyBody := map[string]any{
		"content":   "plain follow-up with no mention",
		"parent_id": rootID,
	}
	preview := previewCommentTriggersForTest(t, issueID, CommentTriggerPreviewRequest{
		Content:  "plain follow-up with no mention",
		ParentID: &rootID,
	})
	requirePreviewAgents(t, preview, roleID)
	if preview.Agents[0].Source != string(commentTriggerSourceConversation) {
		t.Fatalf("continuation preview source = %q, want %q", preview.Agents[0].Source, commentTriggerSourceConversation)
	}

	postCommentForTriggerPreviewTest(t, issueID, replyBody)
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 1 {
		t.Fatalf("queued continuation tasks = %d, want 1", got)
	}
}

// TestCommentTrigger_SquadLeaderFallbackRoutesToRole covers
// routeAssignedSquadLeaderFallback: a member's plain top-level comment on a
// squad-assigned issue led by the Role must route to the Role leader
// (issue_assignee source), even with no runtime. A reply to an agent-authored
// parent would instead hit routeReplyToParentAuthor and return as thread_parent,
// so the fixture must be a plain top-level comment.
func TestCommentTrigger_SquadLeaderFallbackRoutesToRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	roleID := dbfx.Agent(t, roleTestName("m756-role-squad"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	squadID := createCommentTriggerPreviewSquad(t, roleTestName("m756-role-squad-name"), roleID)
	issueID := createCommentTriggerPreviewIssue(t, roleTestName("m756-role-squad-issue"), "squad", squadID)

	preview := previewCommentTriggersForTest(t, issueID, CommentTriggerPreviewRequest{
		Content: "fresh top-level comment",
	})
	if got := len(preview.Agents); got != 1 {
		t.Fatalf("squad leader fallback preview = %+v, want exactly 1 agent", preview.Agents)
	}
	if preview.Agents[0].ID != roleID {
		t.Fatalf("preview agent = %s, want role %s", preview.Agents[0].ID, roleID)
	}
	if preview.Agents[0].Source != string(commentTriggerSourceIssueAssignee) {
		t.Fatalf("squad leader fallback source = %q, want %q", preview.Agents[0].Source, commentTriggerSourceIssueAssignee)
	}

	postCommentForTriggerPreviewTest(t, issueID, map[string]any{
		"content": "fresh top-level comment",
	})
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 1 {
		t.Fatalf("queued squad leader fallback tasks = %d, want 1", got)
	}
}

// TestCommentTrigger_AssigneeFallbackRoutesToRole covers assigneeFallbackAgent:
// a member's top-level comment on an issue assigned to the Role must trigger
// the Role (issue_assignee source), even with no runtime.
func TestCommentTrigger_AssigneeFallbackRoutesToRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	roleID := dbfx.Agent(t, roleTestName("m756-role-assign"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, roleID)

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{
		"content": "fresh top-level comment",
	})
	requirePreviewAgents(t, preview, roleID)
	if preview.Agents[0].Source != string(commentTriggerSourceIssueAssignee) {
		t.Fatalf("assignee fallback source = %q, want %q", preview.Agents[0].Source, commentTriggerSourceIssueAssignee)
	}

	postCommentForTriggerPreviewTest(t, issueID, map[string]any{
		"content": "fresh top-level comment",
	})
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 1 {
		t.Fatalf("queued assignee fallback tasks = %d, want 1", got)
	}
}

// TestCommentTrigger_RuntimelessAgentStillSkipped is the negative side of the
// gap-1 fix: a plain (non-Role) agent with no runtime must stay out of every
// fallback even with the role flag on, so the exemption cannot widen to
// runtime-less Agents.
func TestCommentTrigger_RuntimelessAgentStillSkipped(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	plainID := dbfx.Agent(t, roleTestName("m756-plain-noruntime"), "", testutil.Cols{
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, plainID)

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{
		"content": "top-level comment on runtime-less agent issue",
	})
	if len(preview.Agents) != 0 {
		t.Fatalf("runtime-less agent preview = %+v, want none", preview.Agents)
	}

	postCommentForTriggerPreviewTest(t, issueID, map[string]any{
		"content": "top-level comment on runtime-less agent issue",
	})
	if got := countQueuedCommentTriggerTasks(t, issueID, plainID); got != 0 {
		t.Fatalf("runtime-less agent queued tasks = %d, want 0", got)
	}
}

// TestCommentTrigger_RoleSkippedWhenFeatureFlagOff verifies the exemption is
// gated: with the flag off, a runtime-less Role is dropped like before.
func TestCommentTrigger_RoleSkippedWhenFeatureFlagOff(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, false)

	roleID := dbfx.Agent(t, roleTestName("m756-role-flagoff"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, roleID)

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{
		"content": "top-level comment while flag is off",
	})
	if len(preview.Agents) != 0 {
		t.Fatalf("role preview with flag off = %+v, want none", preview.Agents)
	}

	postCommentForTriggerPreviewTest(t, issueID, map[string]any{
		"content": "top-level comment while flag is off",
	})
	if got := countQueuedCommentTriggerTasks(t, issueID, roleID); got != 0 {
		t.Fatalf("role queued tasks with flag off = %d, want 0", got)
	}
}

// TestCommentTrigger_ArchivedRoleStillSkipped keeps the archived guard honest:
// an archived Role must not be triggered even with the flag on.
func TestCommentTrigger_ArchivedRoleStillSkipped(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	roleID := dbfx.Agent(t, roleTestName("m756-role-archived"), "", testutil.Cols{
		"subtype":         "role",
		"tier_role":       "engineer",
		"use_tiers":       false,
		"permission_mode": "private",
	})
	issueID := setupRoleTriggerIssue(t, roleID)

	dbfx.Exec(t, `UPDATE agent SET archived_at = now() WHERE id = $1`, roleID)

	parentID := dbfx.Comment(t, issueID, "role status update", testutil.Cols{
		"author_type": "agent",
		"author_id":   roleID,
	})

	preview := previewCommentTriggersForTest(t, issueID, CommentTriggerPreviewRequest{
		Content:  "reply to archived role",
		ParentID: &parentID,
	})
	if len(preview.Agents) != 0 {
		t.Fatalf("archived role reply preview = %+v, want none", preview.Agents)
	}
}
