package handler

import (
	"context"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// releaseCardTierBreakerMMX clears the assignee's M-1332 circuit breaker when a
// member assigns or promotes the card. It keys on the actor type, not the
// accountable human: an agent's handoff carries its originator, and must not
// reset the breaker it may be looping on.
func (h *Handler) releaseCardTierBreakerMMX(ctx context.Context, issue db.Issue, actorType string) {
	if actorType == "member" {
		h.TaskService.ClearCardTierFailuresForAgent(ctx, issue, issue.AssigneeID)
	}
}
