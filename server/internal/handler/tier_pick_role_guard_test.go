package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-647: a tier pick is a Role-only affordance. The write boundary must refuse
// an explicit pick for a plain Agent, and must refuse a pick outside the
// mentioning Role even when that Role does not use the legacy use_tiers flag.

func tierNameForTest(t *testing.T, tierID string) string {
	t.Helper()
	var name string
	if err := testPool.QueryRow(context.Background(), `SELECT name FROM model_tier WHERE id = $1`, parseUUID(tierID)).Scan(&name); err != nil {
		t.Fatalf("load tier name %s: %v", tierID, err)
	}
	return name
}

func agentNameForTest(t *testing.T, agentID string) string {
	t.Helper()
	var name string
	if err := testPool.QueryRow(context.Background(), `SELECT name FROM agent WHERE id = $1`, parseUUID(agentID)).Scan(&name); err != nil {
		t.Fatalf("load agent name %s: %v", agentID, err)
	}
	return name
}

// TestTierPickPlainAgentRejected covers the issue assign write (the same
// resolveIssueRunTierOverride helper is shared by quick-create, batch update
// and chat send). Today the server accepts the pick and queues a run.
func TestTierPickPlainAgentRejected(t *testing.T) {
	agentID, _, _, tierFast, _ := tierAgentFixture(t)
	issue := createIssueForTest(t, map[string]any{"title": "M-647 plain agent tier pick", "status": "todo"})
	body := map[string]any{"assignee_type": "agent", "assignee_id": agentID, "tier_id": tierFast}

	rec := testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, body), "id", issue.ID)).ResponseRecorder
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Agent-Role") {
		t.Fatalf("body = %s, want a message naming Agent-Roles", rec.Body.String())
	}
	if got := taskCountFor(t, issue.ID, agentID); got != 0 {
		t.Fatalf("queued tasks = %d, want 0 (a refused pick must not start a run)", got)
	}
}

// TestTierPickResolverContract pins the sentinel at the shared resolver, which
// all four by-id write paths call (issue update, batch update, quick-create and
// chat send). A pick with no tier is untouched.
func TestTierPickResolverContract(t *testing.T) {
	agentID, _, _, tierFast, _ := tierAgentFixture(t)
	ctx := context.Background()
	wsID := parseUUID(testWorkspaceID)
	requester := parseUUID(testUserID)
	target := parseUUID(agentID)

	_, err := testHandler.resolveIssueRunTierOverride(ctx, wsID, target, tierFast, "", "", "", requester)
	if !errors.Is(err, service.ErrTierPickRequiresRole) {
		t.Fatalf("plain Agent tier pick err = %v, want ErrTierPickRequiresRole", err)
	}
	override, err := testHandler.resolveIssueRunTierOverride(ctx, wsID, target, "", "", "", "", requester)
	if err != nil || !override.IsZero() {
		t.Fatalf("no-tier pick = %+v, %v; want zero override and no error", override, err)
	}
}

// TestTierPickOutsideRoleRejected covers the @Role#tier mention path for a
// production-shaped Role (subtype=role, use_tiers=false). The tier exists and
// is enabled, but belongs to a different role key, so the trigger must block.
func TestTierPickOutsideRoleRejected(t *testing.T) {
	fix := setupRoleRun(t, 1, false)
	roleName := agentNameForTest(t, fix.roleID)
	suffix := fmt.Sprint(time.Now().UnixNano())
	foreignTier := insertReturning(t, fmt.Sprintf(`
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, roles)
		VALUES ($1, 'm647-foreign-%s', 5, $2, 'codebuddy', 'm647-model-foreign', 99, true, ARRAY['management']::text[])
		RETURNING id`, suffix), testWorkspaceID, fix.rtB)
	foreignName := tierNameForTest(t, foreignTier)

	issueID := dbfx.Issue(t, "M-647 foreign tier mention "+suffix, testutil.Cols{})
	content := fmt.Sprintf("[@%s#%s](mention://agent/%s) please take a look", roleName, foreignName, fix.roleID)
	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content})
	if len(preview.Agents) != 0 {
		t.Fatalf("preview agents = %d, want 0 (tier outside the Role)", len(preview.Agents))
	}
	found := false
	for _, b := range preview.Blocked {
		if b.TargetID == fix.roleID && b.ReasonCode == ReasonTierUnavailable {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview blocked = %+v, want tier_unavailable for %s", preview.Blocked, fix.roleID)
	}
}

// TestTierPickPlainAgentMentionRejected is the same refusal on the comment
// mention write: @Agent#tier must not enqueue a run for a plain Agent.
func TestTierPickPlainAgentMentionRejected(t *testing.T) {
	agentID, _, _, _, _ := tierAgentFixture(t)
	agentName := agentNameForTest(t, agentID)
	issueID := dbfx.Issue(t, "M-647 plain agent tier mention "+agentName, testutil.Cols{})
	content := fmt.Sprintf("[@%s#tier-fast](mention://agent/%s) please take a look", agentName, agentID)

	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content})
	if len(preview.Agents) != 0 {
		t.Fatalf("preview agents = %d, want 0 (plain Agent cannot pick a tier)", len(preview.Agents))
	}
	found := false
	for _, b := range preview.Blocked {
		if b.TargetID == agentID {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview blocked = %+v, want a block for %s", preview.Blocked, agentID)
	}
}

// TestTierPickValidRoleStillQueues pins the unchanged happy path: a tier in
// the Role's own list still starts a run, stamped with that tier.
func TestTierPickValidRoleStillQueues(t *testing.T) {
	fix := setupRoleRun(t, 2, false)
	issue := createIssueForTest(t, map[string]any{"title": "M-647 valid Role tier pick", "status": "todo"})
	body := map[string]any{"assignee_type": "agent", "assignee_id": fix.roleID, "tier_id": fix.tierB}
	var resp IssueResponse
	testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, body), "id", issue.ID)).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued", resp.RunOutcome)
	}
	if got := taskCountFor(t, issue.ID, fix.roleID); got != 1 {
		t.Fatalf("queued tasks = %d, want 1", got)
	}
	var gotTier string
	if err := testPool.QueryRow(context.Background(),
		`SELECT tier_id::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2`,
		issue.ID, fix.roleID).Scan(&gotTier); err != nil || gotTier != fix.tierB {
		t.Fatalf("task tier = %q, want %q (err %v)", gotTier, fix.tierB, err)
	}
}

// TestTierPickBatchAndChatPlainAgentRejected covers the two other by-id write
// paths: a batch issue assign and a chat message with a tier_id.
func TestTierPickBatchAndChatPlainAgentRejected(t *testing.T) {
	agentID, _, _, tierFast, _ := tierAgentFixture(t)

	issue := createIssueForTest(t, map[string]any{"title": "M-647 batch tier pick", "status": "todo"})
	rec := testutil.Call(t, testHandler.BatchUpdateIssues,
		newRequest(http.MethodPatch, "/api/issues/batch?workspace_id="+testWorkspaceID, map[string]any{
			"issue_ids": []string{issue.ID},
			"updates":   map[string]any{"assignee_type": "agent", "assignee_id": agentID, "tier_id": tierFast},
		})).ResponseRecorder
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Agent-Role") {
		t.Fatalf("batch status = %d, body = %s; want 400 naming Agent-Roles", rec.Code, rec.Body.String())
	}

	runtimeID := createProviderRuntime(t, "m647-chat")
	chatAgentID := createOmpAgent(t, "m647-chat-agent", runtimeID, "", "")
	sessionID := createHandlerTestChatSession(t, chatAgentID)
	chatRec := testutil.Call(t, testHandler.SendChatMessage,
		withURLParam(withChatTestWorkspaceCtx(t, newRequest(http.MethodPost, "/messages", map[string]any{
			"content": "hello", "tier_id": tierFast,
		})), "sessionId", sessionID)).ResponseRecorder
	if chatRec.Code != http.StatusBadRequest || !strings.Contains(chatRec.Body.String(), "Agent-Role") {
		t.Fatalf("chat status = %d, body = %s; want 400 naming Agent-Roles", chatRec.Code, chatRec.Body.String())
	}
}
