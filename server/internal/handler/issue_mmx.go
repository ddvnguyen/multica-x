package handler

import (
	"context"
	"net/http"

	"github.com/multica-ai/multica/server/internal/service"
)

// applyCreateIssueRunOutcome sets resp.RunOutcome and records an audit row when
// a create by an approved mag_ token enqueued a run (M-1195).
func (h *Handler) applyCreateIssueRunOutcome(resp *IssueResponse, res service.IssueCreateResult, suppressRun bool, creatorType, creatorID string, r *http.Request) {
	workspaceID := uuidToString(res.Issue.WorkspaceID)
	resp.RunOutcome = h.createIssueRunOutcome(r, res.Issue, res.AssignedTaskID, suppressRun, creatorType, creatorID, workspaceID)
	if res.AssignedTaskID.Valid && resp.RunOutcome != nil {
		h.recordAgentTokenActing(r.Context(), workspaceID, uuidToString(res.Issue.ID), "")
	}
}

// recordUpdateIssueAgentTokenActing records an audit row when an approved mag_ token
// acts for its creator on an issue update that started a run (M-1195).
func (h *Handler) recordUpdateIssueAgentTokenActing(ctx context.Context, workspaceID, issueID string, status DispatchStatus) {
	if status == DispatchQueued || status == DispatchCoalesced {
		h.recordAgentTokenActing(ctx, workspaceID, issueID, "")
	}
}
