package handler

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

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
// reopen and re-places the clamped cumulative adjustment on the issue's latest
// scored row. Called only from mmxOnIssueStatusChange (flag-guarded).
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

// Retro deltas for PR reviews (M-1258 stage 3).
const (
	mmxRetroPRApprovedDelta       = 5
	mmxRetroPRRequestChangesDelta = -12
)

// recordMmxRetroOnPRReview writes retro events for a PR review (APPROVED /
// CHANGES_REQUESTED) onto every issue currently auto-linked to that PR, then
// re-places the clamped cumulative adjustment. Best-effort and flag-guarded by
// the caller. sourceKey is anchored on review.id so replaying the same review
// never double-counts.
func (h *Handler) recordMmxRetroOnPRReview(ctx context.Context, wsID pgtype.UUID, issueIDs []pgtype.UUID, reviewID int64, state string) {
	if !featureflags.MmxRunScoringEnabled(ctx, h.FeatureFlags) {
		return
	}
	var kind string
	var delta int32
	switch state {
	case "approved":
		kind, delta = "pr_approved", mmxRetroPRApprovedDelta
	case "changes_requested":
		kind, delta = "pr_request_changes", mmxRetroPRRequestChangesDelta
	default:
		return
	}
	for _, issueID := range issueIDs {
		issue, err := h.Queries.GetIssue(ctx, issueID)
		if err != nil {
			continue
		}
		sourceKey := fmt.Sprintf("%s:review:%d:issue:%s", kind, reviewID, uuidToString(issue.ID))
		if _, err := h.Queries.InsertMmxRetroEvent(ctx, db.InsertMmxRetroEventParams{
			WorkspaceID: issue.WorkspaceID,
			IssueID:     issue.ID,
			Kind:        kind,
			Delta:       delta,
			SourceKey:   sourceKey,
		}); err != nil {
			slog.Warn("mmx retro pr review insert failed", "issue_id", uuidToString(issue.ID), "error", err)
			continue
		}
		if err := h.Queries.RecomputeMmxRetroAdjustment(ctx, issue.ID); err != nil {
			slog.Warn("mmx retro recompute failed", "issue_id", uuidToString(issue.ID), "error", err)
		}
	}
	_ = wsID
}
