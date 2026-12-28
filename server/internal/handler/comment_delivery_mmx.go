package handler

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
)

// commentPlannedInTierSlotMMX narrows the delivery "already planned" answer to
// the trigger's agent+tier slot (M-359). Upstream keys accepted input by
// (comment, agent), so without this the run queued for one tier would stand in
// for every other tier the same comment picked. The slot expression matches
// HasActiveTaskForIssueAndAgentInThread. A failed lookup counts as planned,
// which defers the input to replay instead of risking a duplicate run.
func (h *Handler) commentPlannedInTierSlotMMX(ctx context.Context, issueID, agentID, commentID, tierID pgtype.UUID) bool {
	var planned bool
	err := h.DB.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM agent_task_queue
		WHERE issue_id = $1 AND agent_id = $2
		  AND status IN ('queued', 'deferred', 'dispatched', 'running', 'waiting_local_directory')
		  AND (trigger_comment_id = $3 OR $3 = ANY(coalesced_comment_ids))
		  AND COALESCE((context->>'requested_tier_id')::uuid, CASE WHEN tier_explicit THEN tier_id END, '00000000-0000-0000-0000-000000000000'::uuid)
		    = COALESCE($4::uuid, '00000000-0000-0000-0000-000000000000'::uuid)
	)`, issueID, agentID, commentID, tierID).Scan(&planned)
	if err != nil {
		slog.Warn("check planned tier slot failed", "issue_id", uuidToString(issueID), "agent_id", uuidToString(agentID), "error", err)
		return true
	}
	return planned
}
