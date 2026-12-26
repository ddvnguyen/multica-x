package handler

import (
	"context"
	"net/http"

	"github.com/multica-ai/multica/server/internal/service"
)

// applyCreateIssueRunOutcome sets resp.RunOutcome (and records an audit row)
// when an issue create enqueued, or would have enqueued, a run (M-1195).
func (h *Handler) applyCreateIssueRunOutcome(resp *IssueResponse, res service.IssueCreateResult, creatorType, creatorID string, r *http.Request) {
	issue := res.Issue
	assigneeType := issue.AssigneeType
	if !assigneeType.Valid || (assigneeType.String != "agent" && assigneeType.String != "squad") {
		return
	}
	targetType := "agent"
	if assigneeType.String == "squad" {
		targetType = "squad"
	}
	workspaceID := uuidToString(issue.WorkspaceID)
	issueID := uuidToString(issue.ID)
	if res.AssignedTaskID.Valid {
		resp.RunOutcome = &IssueRunOutcome{
			TargetType: targetType,
			TargetID:   uuidToString(issue.AssigneeID),
			Status:     DispatchQueued,
			ReasonCode: ReasonQueued,
		}
		h.recordAgentTokenActing(r.Context(), workspaceID, issueID, "")
		return
	}
	// Report why a create assigned to an agent or squad did not start a run.
	trigger, _ := h.IssueService.WillEnqueueRun(r.Context(), service.IssueTriggerInput{Issue: issue, IsCreate: true}, h.issueTriggerWriteProbe(r, creatorType, creatorID, workspaceID, issue))
	status, reason := DispatchBlocked, ReasonInternalError
	if trigger.DeclineReason != "" {
		status, reason = declinedRunStatus(trigger.DeclineReason), trigger.DeclineReason
	}
	resp.RunOutcome = &IssueRunOutcome{
		TargetType: targetType,
		TargetID:   uuidToString(issue.AssigneeID),
		Status:     status,
		ReasonCode: reason,
	}
}

// recordUpdateIssueAgentTokenActing records an audit row when an approved mag_ token
// acts for its creator on an issue update that started a run (M-1195).
func (h *Handler) recordUpdateIssueAgentTokenActing(ctx context.Context, workspaceID, issueID string, status DispatchStatus) {
	if status == DispatchQueued || status == DispatchCoalesced {
		h.recordAgentTokenActing(ctx, workspaceID, issueID, "")
	}
}
