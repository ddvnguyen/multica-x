
package handler

import (
	"context"
	"errors"

	db "github.com/multica-ai/multica/server/pkg/db/generated"

	"github.com/multica-ai/multica/server/internal/service"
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

// commentEnqueueFailureReason types an enqueue error that reached the response
// (MUL-4525 §2). The admission gate (canInvokeAgent / archived / runtime) already
// ran during resolution, so a failure here is either a fail-closed attribution
// refusal (attribution_blocked, typed via errors.Is) or a rare race /
// infrastructure error that stays an unclassified internal error rather than
// leaking the raw message.
func commentEnqueueFailureReason(err error) DispatchReasonCode {
	if errors.Is(err, service.ErrAttributionFailClosed) {
		return ReasonAttributionBlocked
	}
	if errors.Is(err, service.ErrProjectAccessDenied) {
		return ReasonProjectAccessBlocked
	}
	// M-359: explicit `@agent#tier` that names nothing usable is a sender
	// error (blocked, fix the name), not infrastructure noise.
	if errors.Is(err, service.ErrExplicitTierUnavailable) {
		return ReasonTierUnavailable
	}
	if errors.Is(err, service.ErrRoleAccessDenied) {
		return ReasonInvocationNotAllowed
	}
	return ReasonInternalError
}

