
package handler

import (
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
