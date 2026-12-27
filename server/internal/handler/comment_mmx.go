package handler

import (
	"context"
	"errors"

	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// recordCommentAgentTokenActing records an audit row when an approved mag_ token
// acts for its creator on a comment that started a run (M-1195).
func (h *Handler) recordCommentAgentTokenActing(ctx context.Context, issue db.Issue, comment db.Comment, outcomes []CommentTriggerOutcome) {
	queued := false
	for _, o := range outcomes {
		if o.Status == DispatchQueued || o.Status == DispatchCoalesced {
			queued = true
			break
		}
	}
	if queued {
		h.recordAgentTokenActing(ctx, uuidToString(issue.WorkspaceID), uuidToString(issue.ID), uuidToString(comment.ID))
	}
}

func roleAccessDeniedOrDefault(err error, fallback DispatchReasonCode) DispatchReasonCode {
	if errors.Is(err, service.ErrRoleAccessDenied) {
		return ReasonInvocationNotAllowed
	}
	return fallback
}

// commentEnqueueResultKey is the agent+tier slot a trigger executes in
// (M-359): the same key the resolver dedups on, so multi-tier mentions of
// one agent fan out to their own runs and outcomes. A tier-less trigger keys
// as "agentID:" (empty tier suffix).
func commentEnqueueResultKey(trigger commentAgentTrigger) string {
	return uuidToString(trigger.Agent.ID) + ":" + uuidToString(trigger.TierID)
}
