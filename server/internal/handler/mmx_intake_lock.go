package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

// lockMmxIntakeOnInProgress locks the issue's intake when its status moves to
// in_progress (M-1279). It is flag-guarded and best-effort: a failure is logged
// and never fails the status update.
func (h *Handler) lockMmxIntakeOnInProgress(ctx context.Context, issueID pgtype.UUID, statusChanged bool, newStatus string) {
	if !statusChanged || newStatus != "in_progress" {
		return
	}
	if !featureflags.MmxRunScoringEnabled(ctx, h.FeatureFlags) {
		return
	}
	if _, err := h.Queries.LockMmxTaskIntakeForIssue(ctx, issueID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("mmx intake lock failed", "issue_id", uuidToString(issueID), "error", err)
	}
}
