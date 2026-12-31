package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mmxOnIssueStatusChange is the one MMX hook for an issue status change. It
// locks the intake on -> in_progress (M-1279) and records Owner retro events on
// done / reopen (M-1280). It is flag-guarded and best-effort: a failure is
// logged and never fails the status update.
func (h *Handler) mmxOnIssueStatusChange(ctx context.Context, issue db.Issue, prevStatus, actorType string, statusChanged bool) {
	if !statusChanged || !featureflags.MmxRunScoringEnabled(ctx, h.FeatureFlags) {
		return
	}
	if issue.Status == "in_progress" {
		h.lockMmxIntakeOnInProgress(ctx, issue)
	}
	h.recordMmxRetroOnStatusChange(ctx, issue, prevStatus, actorType)
}

// lockMmxIntakeOnInProgress locks the intake with the tier derived from the
// issue's Complexity property. With no property it locks nothing, so no
// guessed or empty locked row is left behind.
func (h *Handler) lockMmxIntakeOnInProgress(ctx context.Context, issue db.Issue) {
	tier, ok := service.ComplexityTierForIssue(ctx, h.DB, issue)
	if !ok {
		return
	}
	if _, err := h.Queries.LockMmxTaskIntakeForIssue(ctx, db.LockMmxTaskIntakeForIssueParams{
		IssueID:        issue.ID,
		ComplexityTier: tier,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("mmx intake lock failed", "issue_id", uuidToString(issue.ID), "error", err)
	}
}
