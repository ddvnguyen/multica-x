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

// legacyAliasPresetForTest maps a retired agent id to a plain canonical agent
// and a tier, without a client-supplied pick. These aliases predate M-647 and
// must keep working unchanged.
func legacyAliasPresetForTest(t *testing.T, canonicalAgentID, tierID string) string {
	t.Helper()
	legacyID := "aaaaaaaa-aaaa-4aaa-8aaa-" + fmt.Sprintf("%012d", time.Now().UnixNano()%1000000000000)
	if len(legacyID) != 36 {
		t.Fatalf("bad legacy id %q", legacyID)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM agent_preset WHERE workspace_id=$1 AND legacy_agent_id=$2`, parseUUID(testWorkspaceID), parseUUID(legacyID))
	})
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO agent_preset (workspace_id, name, agent_id, tier_id, legacy_agent_id)
		VALUES ($1, $2, $3, $4, $5)`, parseUUID(testWorkspaceID), "M-647 alias "+legacyID,
		parseUUID(canonicalAgentID), parseUUID(tierID), parseUUID(legacyID)); err != nil {
		t.Fatalf("insert legacy alias: %v", err)
	}
	return legacyID
}

func enableAgentPresetsForTest(t *testing.T) {
	t.Helper()
	var previous []byte
	if err := testPool.QueryRow(context.Background(), `SELECT settings FROM workspace WHERE id=$1`, parseUUID(testWorkspaceID)).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `UPDATE workspace SET settings=$1 WHERE id=$2`, previous, parseUUID(testWorkspaceID))
	})
	testPool.Exec(context.Background(), `UPDATE workspace SET settings=COALESCE(settings,'{}'::jsonb)||'{"agent_presets_enabled":true}'::jsonb WHERE id=$1`, parseUUID(testWorkspaceID))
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

	_, err := testHandler.resolveIssueRunTierOverride(ctx, wsID, target, tierFast, "", "", "", requester, false)
	if !errors.Is(err, service.ErrTierPickRequiresRole) {
		t.Fatalf("plain Agent tier pick err = %v, want ErrTierPickRequiresRole", err)
	}
	override, err := testHandler.resolveIssueRunTierOverride(ctx, wsID, target, "", "", "", "", requester, false)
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

// A retired agent id is a server-derived alias, not a client tier pick: the
// canonical agent's preset must still route a plain mention.
func TestLegacyAgentAliasMentionStillWorks(t *testing.T) {
	agentID, _, _, tierFast, _ := tierAgentFixture(t)
	legacyID := legacyAliasPresetForTest(t, agentID, tierFast)
	issueID := dbfx.Issue(t, "M-647 legacy alias mention", testutil.Cols{})

	content := fmt.Sprintf("[@Legacy](mention://agent/%s) please take a look", legacyID)
	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content})
	if len(preview.Agents) != 1 || preview.Agents[0].ID != agentID {
		t.Fatalf("preview agents = %+v, blocked = %+v; want the canonical agent", preview.Agents, preview.Blocked)
	}
}

// A typed #tier suffix is a client pick even when the mention target is a
// retired-agent alias. A plain canonical agent must not be able to ride the
// alias exemption to run an arbitrary tier.
func TestLegacyAgentAliasMentionWithTierSuffixRejected(t *testing.T) {
	agentID, _, _, tierFast, tierSlow := tierAgentFixture(t)
	legacyID := legacyAliasPresetForTest(t, agentID, tierFast)
	issueID := dbfx.Issue(t, "M-647 legacy alias tier mention", testutil.Cols{})

	content := fmt.Sprintf("[@Legacy#%s](mention://agent/%s) please take a look", tierNameForTest(t, tierSlow), legacyID)
	preview := previewCommentTriggersForTest(t, issueID, map[string]any{"content": content})
	if len(preview.Agents) != 0 {
		t.Fatalf("preview agents = %+v, want 0 (client #tier on a plain Agent)", preview.Agents)
	}
	found := false
	for _, b := range preview.Blocked {
		if b.ReasonCode == ReasonTierUnavailable {
			found = true
		}
	}
	if !found {
		t.Fatalf("preview blocked = %+v, want tier_unavailable", preview.Blocked)
	}
}

// Same alias rule on the assign write: a retired assignee id resolves to its
// preset and the run starts even though the canonical agent is not a Role.
func TestLegacyAgentAliasAssignStillWorks(t *testing.T) {
	enableAgentPresetsForTest(t)
	agentID, _, _, tierFast, _ := tierAgentFixture(t)
	legacyID := legacyAliasPresetForTest(t, agentID, tierFast)
	issue := createIssueForTest(t, map[string]any{"title": "M-647 legacy alias assign", "status": "todo"})

	var resp IssueResponse
	testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": legacyID,
		}), "id", issue.ID)).Want(http.StatusOK).JSON(&resp)
	if resp.RunOutcome == nil || resp.RunOutcome.Status != DispatchQueued {
		t.Fatalf("run_outcome = %+v, want queued", resp.RunOutcome)
	}
	if resp.AssigneeID == nil || *resp.AssigneeID != agentID {
		t.Fatalf("assignee = %v, want canonical %s", resp.AssigneeID, agentID)
	}
}

// A client-supplied preset_id is an explicit pick and must be refused for a
// plain Agent, unlike the server-derived alias above.
func TestTierPickClientPresetPlainAgentRejected(t *testing.T) {
	enableAgentPresetsForTest(t)
	agentID, _, _, tierFast, _ := tierAgentFixture(t)
	presetID := dbfx.Insert(t, "agent_preset", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "M-647 client preset " + fmt.Sprint(time.Now().UnixNano()),
		"agent_id":     agentID,
		"tier_id":      tierFast,
	})
	issue := createIssueForTest(t, map[string]any{"title": "M-647 client preset pick", "status": "todo"})

	rec := testutil.Call(t, testHandler.UpdateIssue,
		withURLParam(newRequest(http.MethodPut, "/api/issues/"+issue.ID, map[string]any{
			"assignee_type": "agent", "assignee_id": agentID, "preset_id": presetID,
		}), "id", issue.ID)).ResponseRecorder
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "Agent-Role") {
		t.Fatalf("status = %d, body = %s; want 400 naming Agent-Roles", rec.Code, rec.Body.String())
	}
}
