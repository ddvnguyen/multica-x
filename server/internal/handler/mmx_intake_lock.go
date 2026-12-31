package handler

import (
	"context"
	"errors"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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

// lockMmxIntakeOnInProgress locks the intake on in_progress. A saved profile is
// locked exactly as saved. Without one, the tier is derived from the Complexity
// property and locked with that tier's budgets. With neither, nothing is written.
func (h *Handler) lockMmxIntakeOnInProgress(ctx context.Context, issue db.Issue) {
	_, err := h.Queries.LockSavedMmxTaskIntake(ctx, issue.ID)
	if err == nil {
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("mmx intake lock failed", "issue_id", uuidToString(issue.ID), "error", err)
		return
	}
	tier, ok := service.ComplexityTierForIssue(ctx, h.DB, issue)
	if !ok {
		return
	}
	in := service.IntakeForTier(tier, uuidToString(issue.ID), "", 0, 0, nil)
	var eff pgtype.Int8
	if in.ExpectedEffTokens != nil {
		eff = pgtype.Int8{Int64: *in.ExpectedEffTokens, Valid: true}
	}
	if _, err := h.Queries.LockMmxTaskIntakeForIssue(ctx, db.LockMmxTaskIntakeForIssueParams{
		IssueID:             issue.ID,
		ComplexityTier:      pgtype.Text{String: in.ComplexityTier, Valid: true},
		ComplexityScore:     pgtype.Float8{Float64: in.ComplexityScore, Valid: true},
		ScopeRepos:          in.ScopeRepos,
		ScopeLayer:          in.ScopeLayer,
		ScopeAcCount:        pgtype.Int4{Int32: int32(in.ScopeACCount), Valid: true},
		ScopeEstFiles:       pgtype.Int4{Int32: int32(in.ScopeEstFiles), Valid: true},
		ExpectedWorktimeMin: pgtype.Float8{Float64: in.ExpectedWorktimeMin, Valid: true},
		ExpectedEffTokens:   eff,
		ExpectedTurns:       pgtype.Int4{Int32: int32(in.ExpectedTurns), Valid: true},
		ExpectedHandoffs:    pgtype.Int4{Int32: int32(in.ExpectedHandoffs), Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("mmx intake lock failed", "issue_id", uuidToString(issue.ID), "error", err)
	}
}
