package handler

import (
	"context"
	"log/slog"

	"github.com/multica-ai/multica/server/internal/middleware"
)


// recordAgentTokenActing inserts an audit row when an approved mag_ token acts
// for its creator (Owner) on a write that started a run (M-1195).
func (h *Handler) recordAgentTokenActing(ctx context.Context, workspaceID, issueID, commentID string) {
	tokenID := middleware.ActingForTokenIDFromContext(ctx)
	if tokenID == "" {
		return
	}
	if _, err := h.DB.Exec(ctx, `INSERT INTO agent_token_acting_record (workspace_id, agent_token_id, issue_id, comment_id) VALUES ($1::uuid, $2::uuid, NULLIF($3, '')::uuid, NULLIF($4, '')::uuid)`,
		workspaceID, tokenID, issueID, commentID); err != nil {
		slog.Warn("record agent token acting failed", "error", err)
	}
}

