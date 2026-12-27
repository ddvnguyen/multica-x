package handler

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
)

// recordBarrierReleaseCauseMMX names the member whose barrier_closing_statuses
// change released an armed blockers_done wait (M-1007). A settings edit touches
// no issue row, so no trigger records who ended the wait, and the upstream wake
// gate refuses a release with no cause. Rules already named, asleep or still
// blocked are left alone, so nothing fires retroactively.
func (h *Handler) recordBarrierReleaseCauseMMX(ctx context.Context, workspaceID pgtype.UUID, userID string, settings any) {
	incoming, ok := settings.(map[string]any)
	if !ok || userID == "" {
		return
	}
	if _, changed := incoming[issuestatus.BarrierClosingStatusesKey]; !changed {
		return
	}
	_, err := h.DB.Exec(ctx, `UPDATE issue_wakeup
		SET condition = condition || jsonb_build_object('released_by',
			jsonb_build_object('actor_type', 'member', 'actor_id', $2::text))
		WHERE workspace_id = $1 AND system_rule = 'blockers_done'
		  AND next_fire_at IS NOT NULL AND NOT condition ? 'released_by'
		  AND NOT issue_has_open_blockers(workspace_id, issue_id)`, workspaceID, userID)
	if err != nil {
		slog.Warn("record barrier release cause failed", "workspace_id", uuidToString(workspaceID), "error", err)
	}
}
