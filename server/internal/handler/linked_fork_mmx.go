package handler

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/agent"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Rec 1 (M-1059): cross-issue warm session forking.
//
// A task with no resumable session of its own on the issue (or on a new
// comment thread) can still continue from a warm session on an explicitly
// linked parent/child issue. For every SessionForkSupported provider the
// server offers that session through the same PriorForkParent* contract the
// same-issue thread fork populates; the daemon's decideWarmFork still enforces
// warmth, context ceiling, model-switch and reachability. Gated by
// mmx_session_policy; the existing dsh LinkedPriorSession* seeding stays
// untouched alongside it.
func applyLinkedPriorForkParent(ctx context.Context, h *Handler, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	applyLinkedPriorForkParentWith(ctx, h, task, resp, h.taskRuntimeProvider, h.linkedPriorSession)
}

// applyLinkedPriorForkParentWith is the testable core behind
// applyLinkedPriorForkParent: the provider lookup and linked-session lookup are
// injected so every gate can be exercised without a database.
func applyLinkedPriorForkParentWith(
	ctx context.Context,
	h *Handler,
	task *db.AgentTaskQueue,
	resp *AgentTaskResponse,
	providerOf func(context.Context, pgtype.UUID) string,
	linkedOf func(context.Context, pgtype.UUID, pgtype.UUID, pgtype.UUID) (linkedPriorSessionCandidate, bool),
) {
	if !featureflags.MmxSessionPolicyEnabled(ctx, h.FeatureFlags) {
		return
	}
	// A forced-fresh run (including a rerun that drops a poisoned session) never
	// forks, and a same-issue session or same-issue thread fork always wins.
	if task.ForceFreshSession || resp.PriorSessionID != "" || resp.PriorForkParentSessionID != "" {
		return
	}
	provider := providerOf(ctx, task.RuntimeID)
	if !agent.SessionForkSupported(provider) {
		return
	}
	linked, ok := linkedOf(ctx, task.AgentID, task.IssueID, task.RuntimeID)
	if !ok || !linked.SessionID.Valid || linked.runtimeID != task.RuntimeID {
		return
	}
	resp.PriorForkParentSessionID = linked.SessionID.String
	resp.PriorForkParentWorkDir = linked.WorkDir.String
	if linked.TerminalAt.Valid {
		resp.PriorForkParentEndedAt = linked.TerminalAt.Time.UTC().Format(time.RFC3339)
	}
	resp.PriorForkParentContextTokens = linked.LastContextTokens
	resp.PriorForkParentModel = linked.PriorModel
	if resp.PriorWorkDir == "" && linked.WorkDir.Valid {
		resp.PriorWorkDir = linked.WorkDir.String
	}
}
