
package handler

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
)

// applyCreateIssueRunOutcome sets resp.RunOutcome (and records an audit row)
// when an issue create enqueued a run (M-1195).
func (h *Handler) applyCreateIssueRunOutcome(resp *IssueResponse, res service.IssueCreateResult, assigneeType pgtype.Text, assigneeID pgtype.UUID, workspaceID, issueID string, r *http.Request) {
	targetType := "agent"
	if assigneeType.Valid && assigneeType.String == "squad" {
		targetType = "squad"
	}
	if res.AssignedTaskID.Valid && assigneeType.Valid && (assigneeType.String == "agent" || assigneeType.String == "squad") {
		resp.RunOutcome = &IssueRunOutcome{
			TargetType: targetType,
			TargetID:   uuidToString(assigneeID),
			Status:     DispatchQueued,
			ReasonCode: ReasonQueued,
		}
		h.recordAgentTokenActing(r.Context(), workspaceID, issueID, "")
	}
}


// recordUpdateIssueAgentTokenActing records an audit row when an approved mag_ token
// acts for its creator on an issue update that started a run (M-1195).
func (h *Handler) recordUpdateIssueAgentTokenActing(ctx interface{ Value(any) any }, workspaceID, issueID string, outcome *IssueRunOutcome) {
	_ = ctx
	if outcome != nil && (outcome.Status == DispatchQueued || outcome.Status == DispatchCoalesced) {
		h.recordAgentTokenActing(ctx.(context.Context), workspaceID, issueID, "")
	}
}
