package handler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Retro deltas for Owner status decisions (M-1258 stage 3). Only a human member
// moves an issue to done or reopens it; an agent's status change never scores.
const (
	mmxRetroOwnerDoneDelta   = 5
	mmxRetroOwnerReopenDelta = -20
)

// recordMmxRetroOnStatusChange writes the retro event for an Owner done or
// reopen and recomputes the clamped cumulative adjustment. It is flag-guarded
// and best-effort: a failure is logged and never fails the status update.
func (h *Handler) recordMmxRetroOnStatusChange(ctx context.Context, issue db.Issue, prevStatus, actorType string) {
	if prevStatus == issue.Status || actorType != "member" {
		return
	}
	var kind string
	var delta int32
	switch {
	case issue.Status == "done":
		kind, delta = "owner_done", mmxRetroOwnerDoneDelta
	case prevStatus == "done":
		kind, delta = "owner_reopen", mmxRetroOwnerReopenDelta
	default:
		return
	}
	if !featureflags.MmxRunScoringEnabled(ctx, h.FeatureFlags) {
		return
	}
	// The key ties the event to this status change: replaying the same change
	// hits ON CONFLICT and never double-counts.
	sourceKey := fmt.Sprintf("%s:%s:%s", kind, uuidToString(issue.ID), issue.UpdatedAt.Time.UTC().Format(time.RFC3339Nano))
	if _, err := h.Queries.InsertMmxRetroEvent(ctx, db.InsertMmxRetroEventParams{
		WorkspaceID: issue.WorkspaceID,
		IssueID:     issue.ID,
		Kind:        kind,
		Delta:       delta,
		SourceKey:   sourceKey,
	}); err != nil {
		slog.Warn("mmx retro event insert failed", "issue_id", uuidToString(issue.ID), "error", err)
		return
	}
	if err := h.Queries.RecomputeMmxRetroAdjustment(ctx, issue.ID); err != nil {
		slog.Warn("mmx retro recompute failed", "issue_id", uuidToString(issue.ID), "error", err)
	}
}
