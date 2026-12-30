package handler

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// hydrateIssueTimelineTaskStamps restores the run stamp that upstream's
// compact timeline projection (ListIssueTimelineTasks) omits: tier, model
// override, tier member and provider session (M-1284). One batched query per
// page by task id; a page whose rows already carry the stamps (run history)
// skips it. Mutates both slices so the downstream hydrators — tier names,
// DSH session links and session costs — see the same stamped rows.
func (h *Handler) hydrateIssueTimelineTaskStamps(
	ctx context.Context,
	tasks []db.AgentTaskQueue,
	resp []AgentTaskResponse,
) {
	if h.Queries == nil || len(tasks) == 0 || len(resp) != len(tasks) {
		return
	}
	needed := false
	for i := range tasks {
		t := &tasks[i]
		if !t.TierID.Valid && !t.ModelOverride.Valid && !t.SessionID.Valid && !t.TierMemberID.Valid {
			needed = true
			break
		}
	}
	if !needed {
		return
	}
	taskIDs := make([]pgtype.UUID, len(tasks))
	for i := range tasks {
		taskIDs[i] = tasks[i].ID
	}
	rows, err := h.Queries.ListTimelineTaskStamps(ctx, taskIDs)
	if err != nil {
		// Display metadata only: a lookup failure leaves rows as upstream
		// projected them rather than failing the timeline read.
		slog.Warn("hydrate issue timeline task stamps failed", "error", err)
		return
	}
	byID := make(map[string]db.ListTimelineTaskStampsRow, len(rows))
	for _, row := range rows {
		byID[uuidToString(row.ID)] = row
	}
	for i := range tasks {
		row, ok := byID[uuidToString(tasks[i].ID)]
		if !ok {
			continue
		}
		tasks[i].SessionID = row.SessionID
		tasks[i].ModelOverride = row.ModelOverride
		tasks[i].TierID = row.TierID
		tasks[i].TierMemberID = row.TierMemberID
		tasks[i].TierExplicit = row.TierExplicit
		tasks[i].TierParked = row.TierParked
		tasks[i].TierQualityFallback = row.TierQualityFallback
		tasks[i].TierQualityUnverified = row.TierQualityUnverified

		resp[i].SessionID = textValue(row.SessionID)
		resp[i].ModelOverride = textValue(row.ModelOverride)
		resp[i].TierID = uuidToString(row.TierID)
		resp[i].TierMemberID = uuidToString(row.TierMemberID)
		resp[i].TierExplicit = row.TierExplicit
		resp[i].TierParked = row.TierParked
		resp[i].TierQualityFallback = row.TierQualityFallback
		resp[i].TierQualityUnverified = row.TierQualityUnverified
	}
}

func textValue(t pgtype.Text) string {
	if !t.Valid {
		return ""
	}
	return t.String
}
