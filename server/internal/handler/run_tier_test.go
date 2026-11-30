package handler

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// TestSetRunTierPointers pins the display contract of a hydrated stamp: every
// field the run knows is copied, and a field it does not know stays nil so the
// JSON key is omitted instead of serialising an empty string (M-683).
func TestSetRunTierPointers(t *testing.T) {
	var tierID, tierName, modelOverride, runtimeID *string
	setRunTierPointers(&tierID, &tierName, &modelOverride, &runtimeID, runTierStamp{
		TierID:        "11111111-1111-1111-1111-111111111111",
		TierName:      "fast",
		ModelOverride: "claude-sonnet-4",
		RuntimeID:     "22222222-2222-2222-2222-222222222222",
	})
	if tierID == nil || *tierID != "11111111-1111-1111-1111-111111111111" {
		t.Errorf("tier_id = %v, want the stamped id", tierID)
	}
	if tierName == nil || *tierName != "fast" {
		t.Errorf("tier_name = %v, want fast", tierName)
	}
	if modelOverride == nil || *modelOverride != "claude-sonnet-4" {
		t.Errorf("model_override = %v, want claude-sonnet-4", modelOverride)
	}
	if runtimeID == nil || *runtimeID != "22222222-2222-2222-2222-222222222222" {
		t.Errorf("runtime_id = %v, want the stamped runtime", runtimeID)
	}

	// A deleted tier keeps the id and the model so the client can still name
	// the run; only the name is missing.
	tierID, tierName, modelOverride, runtimeID = nil, nil, nil, nil
	setRunTierPointers(&tierID, &tierName, &modelOverride, &runtimeID, runTierStamp{
		TierID:        "33333333-3333-3333-3333-333333333333",
		ModelOverride: "gemini-4-neon",
	})
	if tierID == nil || *tierID != "33333333-3333-3333-3333-333333333333" {
		t.Errorf("deleted-tier id = %v, want the stamped id", tierID)
	}
	if tierName != nil {
		t.Errorf("deleted-tier name = %v, want nil", *tierName)
	}
	if modelOverride == nil || *modelOverride != "gemini-4-neon" {
		t.Errorf("deleted-tier model = %v, want gemini-4-neon", modelOverride)
	}
	if runtimeID != nil {
		t.Errorf("deleted-tier runtime = %v, want nil", *runtimeID)
	}

	// An untiered run leaves every pointer nil.
	tierID, tierName, modelOverride, runtimeID = nil, nil, nil, nil
	setRunTierPointers(&tierID, &tierName, &modelOverride, &runtimeID, runTierStamp{})
	if tierID != nil || tierName != nil || modelOverride != nil || runtimeID != nil {
		t.Errorf("empty stamp produced fields: %v %v %v %v", tierID, tierName, modelOverride, runtimeID)
	}
}

// TestRunTierHydrationSkipsEmptyPages guards the "no query at all" half of the
// contract. The handler has a nil DB and Queries, so any attempt to read would
// panic: pages without a source run must return before touching the database.
// That is what keeps comment, timeline and chat lists free of needless queries
// (M-660, M-683).
func TestRunTierHydrationSkipsEmptyPages(t *testing.T) {
	h := &Handler{}
	ctx := context.Background()
	const workspaceID = "11111111-1111-1111-1111-111111111111"

	comments := []CommentResponse{
		{ID: "c1", AuthorType: "member", SourceTaskID: strPtr("44444444-4444-4444-4444-444444444444")},
		{ID: "c2", AuthorType: "agent"},
	}
	h.hydrateCommentRunTiers(ctx, workspaceID, comments)
	for _, c := range comments {
		if c.SourceTierID != nil || c.SourceTierName != nil || c.SourceModelOverride != nil {
			t.Errorf("comment %s got a stamp without an agent source run", c.ID)
		}
	}

	entries := []TimelineEntry{
		{ID: "t1", Type: "activity"},
		{ID: "t2", Type: "comment", ActorType: "agent"},
	}
	h.hydrateTimelineRunTiers(ctx, workspaceID, entries)

	messages := []ChatMessageResponse{
		{ID: "m1", Role: "user"},
		{ID: "m2", Role: "assistant"},
	}
	h.hydrateChatMessageRunTiers(ctx, workspaceID, messages)
	for _, m := range messages {
		if m.TierID != nil || m.TierName != nil || m.ModelOverride != nil {
			t.Errorf("message %s got a stamp without a task id", m.ID)
		}
	}

	var pending PendingChatTaskResponse
	h.hydratePendingChatTaskRunTier(ctx, workspaceID, &pending)
	h.hydratePendingChatTaskRunTier(ctx, workspaceID, nil)
	if pending.TierID != nil || pending.TierName != nil || pending.ModelOverride != nil {
		t.Error("empty pending task got a stamp")
	}
}

// TestLookupRunTierStampsIgnoresInvalidIDs pins the input guard: a malformed
// task id must be skipped rather than failing the whole page, and an empty
// workspace must short-circuit before the query.
func TestLookupRunTierStampsIgnoresInvalidIDs(t *testing.T) {
	h := &Handler{}
	if stamps := h.lookupRunTierStamps(context.Background(), "11111111-1111-1111-1111-111111111111", []string{"not-a-uuid"}); len(stamps) != 0 {
		t.Errorf("invalid id produced %d stamps", len(stamps))
	}
	if stamps := h.lookupRunTierStamps(context.Background(), "", []string{"44444444-4444-4444-4444-444444444444"}); len(stamps) != 0 {
		t.Errorf("empty workspace produced %d stamps", len(stamps))
	}
	if stamps := h.lookupRunTierStamps(context.Background(), "11111111-1111-1111-1111-111111111111", nil); len(stamps) != 0 {
		t.Errorf("empty page produced %d stamps", len(stamps))
	}
}

// TestHydrateChatRunTiers covers both chat carriers: assistant messages and
// the live pending-task row. Only assistant rows are looked up, and the same
// batch helper feeds both paths so a chat turn names its tier/model without
// the client fetching the task list (M-683).
func TestHydrateChatRunTiers(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	agentID := createHandlerTestAgent(t, "AgentChatRunTier", []byte("[]"))

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "chat-fast",
		"idx":          2,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id":     handlerTestRuntimeID(t),
		"status":         "running",
		"tier_id":        tierID,
		"model_override": "claude-haiku-4",
	})

	messages := []ChatMessageResponse{
		{ID: "assistant-1", Role: "assistant", TaskID: strPtr(taskID)},
		{ID: "user-1", Role: "user"},
	}
	testHandler.hydrateChatMessageRunTiers(ctx, testWorkspaceID, messages)
	if messages[0].TierID == nil || *messages[0].TierID != tierID {
		t.Errorf("assistant tier_id = %v, want %s", messages[0].TierID, tierID)
	}
	if messages[0].TierName == nil || *messages[0].TierName != "chat-fast" {
		t.Errorf("assistant tier_name = %v, want chat-fast", messages[0].TierName)
	}
	if messages[0].ModelOverride == nil || *messages[0].ModelOverride != "claude-haiku-4" {
		t.Errorf("assistant model_override = %v, want claude-haiku-4", messages[0].ModelOverride)
	}
	if messages[1].TierID != nil || messages[1].TierName != nil || messages[1].ModelOverride != nil {
		t.Error("user message got a run stamp")
	}

	pending := PendingChatTaskResponse{TaskID: taskID}
	testHandler.hydratePendingChatTaskRunTier(ctx, testWorkspaceID, &pending)
	if pending.TierName == nil || *pending.TierName != "chat-fast" {
		t.Errorf("pending tier_name = %v, want chat-fast", pending.TierName)
	}
	if pending.ModelOverride == nil || *pending.ModelOverride != "claude-haiku-4" {
		t.Errorf("pending model_override = %v, want claude-haiku-4", pending.ModelOverride)
	}
}

// TestListCommentsHydratesRunTierStamp covers the read-time hydration that lets
// a newly-arrived agent comment name its tier/model before the client's task
// cache loads. The tier name is resolved from the catalog (so a rename shows on
// the next read), while the id and model come from the run itself.
func TestListCommentsHydratesRunTierStamp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	issueID := createIssueForTimeline(t, "hydrate comment run tier")
	agentID := createHandlerTestAgent(t, "AgentCommentRunTier", []byte("[]"))

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "fast",
		"idx":          0,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	runtimeID := handlerTestRuntimeID(t)
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id":     runtimeID,
		"status":         "running",
		"issue_id":       issueID,
		"tier_id":        tierID,
		"model_override": "claude-sonnet-4",
	})

	var commentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content, source_task_id)
		VALUES ($1, $2, 'agent', $3, 'shipped', $4)
		RETURNING id
	`, testWorkspaceID, issueID, agentID, taskID).Scan(&commentID); err != nil {
		t.Fatalf("seed agent comment: %v", err)
	}

	_, rows := listComments(t, issueID, "")
	var got *CommentResponse
	for i := range rows {
		if rows[i].ID == commentID {
			got = &rows[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("agent comment %s missing from ListComments", commentID)
	}
	if got.SourceTierID == nil || *got.SourceTierID != tierID {
		t.Errorf("source_tier_id = %v, want %s", got.SourceTierID, tierID)
	}
	if got.SourceTierName == nil || *got.SourceTierName != "fast" {
		t.Errorf("source_tier_name = %v, want fast", got.SourceTierName)
	}
	if got.SourceModelOverride == nil || *got.SourceModelOverride != "claude-sonnet-4" {
		t.Errorf("source_model_override = %v, want claude-sonnet-4", got.SourceModelOverride)
	}
	if got.SourceRuntimeID == nil || *got.SourceRuntimeID != runtimeID {
		t.Errorf("source_runtime_id = %v, want %s", got.SourceRuntimeID, runtimeID)
	}

	// A rename is visible on the next read: the name is not stored on the row.
	if _, err := testPool.Exec(ctx, `UPDATE model_tier SET name = $1 WHERE id = $2`, "fast-renamed", tierID); err != nil {
		t.Fatalf("rename tier: %v", err)
	}
	_, rows = listComments(t, issueID, "")
	for i := range rows {
		if rows[i].ID != commentID {
			continue
		}
		if rows[i].SourceTierName == nil || *rows[i].SourceTierName != "fast-renamed" {
			t.Errorf("source_tier_name after rename = %v, want fast-renamed", rows[i].SourceTierName)
		}
	}
}

// TestListTimelineHydratesRunTierStamp is the TimelineEntry twin: the header
// renders from the timeline, so the same stamp must be present there.
func TestListTimelineHydratesRunTierStamp(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	issueID := createIssueForTimeline(t, "hydrate timeline run tier")
	agentID := createHandlerTestAgent(t, "AgentTimelineRunTier", []byte("[]"))

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id": testWorkspaceID,
		"name":         "smart",
		"idx":          1,
		"enabled":      true,
	})
	t.Cleanup(func() {
		testPool.Exec(context.Background(), `DELETE FROM model_tier WHERE id = $1`, tierID)
	})

	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"runtime_id":     handlerTestRuntimeID(t),
		"status":         "running",
		"issue_id":       issueID,
		"tier_id":        tierID,
		"model_override": "gemini-4-neon",
	})

	var commentID string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO comment (workspace_id, issue_id, author_type, author_id, content, source_task_id)
		VALUES ($1, $2, 'agent', $3, 'done', $4)
		RETURNING id
	`, testWorkspaceID, issueID, agentID, taskID).Scan(&commentID); err != nil {
		t.Fatalf("seed agent comment: %v", err)
	}

	entries, status := fetchTimeline(t, issueID)
	if status != 200 {
		t.Fatalf("ListTimeline status = %d", status)
	}
	var got *TimelineEntry
	for i := range entries {
		if entries[i].ID == commentID {
			got = &entries[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("comment %s missing from timeline", commentID)
	}
	if got.SourceTierID == nil || *got.SourceTierID != tierID {
		t.Errorf("source_tier_id = %v, want %s", got.SourceTierID, tierID)
	}
	if got.SourceTierName == nil || *got.SourceTierName != "smart" {
		t.Errorf("source_tier_name = %v, want smart", got.SourceTierName)
	}
	if got.SourceModelOverride == nil || *got.SourceModelOverride != "gemini-4-neon" {
		t.Errorf("source_model_override = %v, want gemini-4-neon", got.SourceModelOverride)
	}
}
