package handler

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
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
	if _, err := h.Queries.LockMmxTaskIntakeForIssue(ctx, issueID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Auto-create an intake profile for active issues that never got
			// one via PUT, so tier/expected stay NULL but the row exists.
			in := service.ComputeIntake("", "", 0, 0, nil)
			in.Source = "auto"
			lockedAt := pgtype.Timestamptz{Time: time.Now(), Valid: true}
			_, _ = h.Queries.UpsertMmxTaskIntake(ctx, db.UpsertMmxTaskIntakeParams{
				IssueID:             issueID,
				ComplexityTier:      in.ComplexityTier,
				ComplexityScore:     in.ComplexityScore,
				ScopeRepos:          []string{},
				ScopeLayer:          in.ScopeLayer,
				ScopeAcCount:        int32(in.ScopeACCount),
				ScopeEstFiles:       int32(in.ScopeEstFiles),
				ExpectedWorktimeMin: in.ExpectedWorktimeMin,
				ExpectedEffTokens:   int8Param(in.ExpectedEffTokens),
				ExpectedTurns:       int32(in.ExpectedTurns),
				ExpectedHandoffs:    int32(in.ExpectedHandoffs),
				LockedAt:            lockedAt,
				Source:              in.Source,
			})
			_, _ = h.Queries.LockMmxTaskIntakeForIssue(ctx, issueID)
		} else {
			slog.Warn("mmx intake lock failed", "issue_id", uuidToString(issueID), "error", err)
		}
	}
}
