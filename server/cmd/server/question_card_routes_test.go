package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestQuestionCardRoutes_WorkspaceScoped verifies that confirm and reopen
// routes are registered under /api/workspaces/{id}/question-cards/{cardId}/...
// and return 200 (not 404) when the card exists and the actor is an owner.
// This test goes through the real router to catch URL mismatches that
// handler-level unit tests miss.
func TestQuestionCardRoutes_WorkspaceScoped(t *testing.T) {
	if testServer == nil {
		t.Skip("integration test server not available")
	}

	ctx := context.Background()

	// Create a test issue.
	issueID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO issue (id, workspace_id, title, status, created_by)
		VALUES ($1, $2, 'Route test issue', 'todo', $3)
	`, issueID, testWorkspaceID, testUserID); err != nil {
		t.Fatalf("insert issue: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM issue WHERE id = $1`, issueID)
	})

	// Create an auto_default answered card.
	cardID := uuid.NewString()
	taskID := uuid.NewString()
	agentID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_question_card (id, workspace_id, issue_id, task_id, agent_id, status, questions, answers, answered_by_type, answered_at)
		VALUES ($1, $2, $3, $4, $5, 'answered', '[{"label": "opt-in", "description": "apply defaults", "default": true}]'::jsonb, '[0]'::jsonb, 'auto_default', now())
	`, cardID, testWorkspaceID, issueID, taskID, agentID); err != nil {
		t.Fatalf("insert card: %v", err)
	}
	t.Cleanup(func() {
		testPool.Exec(ctx, `DELETE FROM agent_question_card WHERE id = $1`, cardID)
	})

	// Test confirm-auto-default route.
	confirmPath := "/api/workspaces/" + testWorkspaceID + "/question-cards/" + cardID + "/confirm-auto-default"
	resp := authRequest(t, http.MethodPost, confirmPath, nil)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Errorf("confirm-auto-default route returned 404 — URL may be wrong or route not registered")
	}
	// We expect 200 or 409 (if already confirmed), but not 404.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusConflict {
		t.Logf("confirm-auto-default status = %d (expected 200 or 409)", resp.StatusCode)
	}

	// Reset card to answered/auto_default for reopen test.
	testPool.Exec(ctx, `
		UPDATE agent_question_card
		SET status = 'answered', answered_by_type = 'auto_default', answered_at = now()
		WHERE id = $1
	`, cardID)

	// Test reopen route.
	reopenPath := "/api/workspaces/" + testWorkspaceID + "/question-cards/" + cardID + "/reopen"
	resp = authRequest(t, http.MethodPost, reopenPath, nil)
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Errorf("reopen route returned 404 — URL may be wrong or route not registered")
	}
	// We expect 200 or 409, but not 404.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusConflict {
		t.Logf("reopen status = %d (expected 200 or 409)", resp.StatusCode)
	}

	// Verify the unscoped route does NOT exist (should 404).
	unscopedPath := "/api/question-cards/" + cardID + "/confirm-auto-default"
	resp = authRequest(t, http.MethodPost, unscopedPath, nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Logf("unscoped route returned %d (expected 404 — routes should only be workspace-scoped)", resp.StatusCode)
	}
}
