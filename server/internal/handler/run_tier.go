package handler

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
)

// runTierStamp is the read-time tier stamp of one run, hydrated onto payloads
// that only carry the run id (a comment's source_task_id, a chat message's
// task_id) so their surfaces can name the tier and model immediately (M-683).
//
// It is display-only: TierName is resolved from the workspace tier catalog at
// read time, so a rename is visible on the next read and a deleted tier simply
// leaves it empty. The client falls back to the model, then the id prefix.
type runTierStamp struct {
	TierID        string
	TierName      string
	ModelOverride string
	RuntimeID     string
}

// lookupRunTierStamps batch-reads the tier stamp for the given run ids. One
// query for the rows plus one for the tier catalog, and none at all when no id
// was supplied — a comment list must never query per row (M-660, M-683).
//
// A lookup failure returns an empty map: the tier/model indicator is cosmetic,
// so a missing name must never fail the comment, timeline or chat response.
func (h *Handler) lookupRunTierStamps(ctx context.Context, workspaceID string, taskIDs []string) map[string]runTierStamp {
	stamps := make(map[string]runTierStamp, len(taskIDs))
	if len(taskIDs) == 0 || workspaceID == "" {
		return stamps
	}

	ids := make([]pgtype.UUID, 0, len(taskIDs))
	seen := make(map[string]struct{}, len(taskIDs))
	for _, id := range taskIDs {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		parsed, err := util.ParseUUID(id)
		if err != nil {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, parsed)
	}
	if len(ids) == 0 {
		return stamps
	}

	rows, err := h.DB.Query(ctx, `
		SELECT t.id::text,
		       COALESCE(t.tier_id::text, ''),
		       COALESCE(t.model_override, ''),
		       COALESCE(t.runtime_id::text, '')
		FROM agent_task_queue t
		JOIN agent a ON a.id = t.agent_id
		WHERE a.workspace_id = $1 AND t.id = ANY($2)`,
		parseUUID(workspaceID), ids)
	if err != nil {
		slog.Warn("hydrate run tier stamps failed", "workspace_id", workspaceID, "error", err)
		return stamps
	}
	defer rows.Close()

	tierIDs := make([]string, 0, len(ids))
	for rows.Next() {
		var id, tierID, modelOverride, runtimeID string
		if err := rows.Scan(&id, &tierID, &modelOverride, &runtimeID); err != nil {
			slog.Warn("scan run tier stamp failed", "workspace_id", workspaceID, "error", err)
			return stamps
		}
		stamps[id] = runTierStamp{
			TierID:        tierID,
			ModelOverride: modelOverride,
			RuntimeID:     runtimeID,
		}
		if tierID != "" {
			tierIDs = append(tierIDs, tierID)
		}
	}
	if err := rows.Err(); err != nil {
		slog.Warn("read run tier stamps failed", "workspace_id", workspaceID, "error", err)
	}
	if len(tierIDs) == 0 {
		return stamps
	}

	tiers, err := h.Queries.ListModelTiers(ctx, parseUUID(workspaceID))
	if err != nil {
		// Names are cosmetic; the model override or id prefix still renders.
		slog.Warn("hydrate run tier names failed", "workspace_id", workspaceID, "error", err)
		return stamps
	}
	names := tierNameIndex(tiers)
	for id, stamp := range stamps {
		if stamp.TierID != "" {
			stamp.TierName = names[stamp.TierID]
			stamps[id] = stamp
		}
	}
	return stamps
}

// hydrateCommentRunTiers fills the source_* tier fields on a page of comments
// from their source run. Only agent comments with a source_task_id are looked
// up, and only once per page.
func (h *Handler) hydrateCommentRunTiers(ctx context.Context, workspaceID string, resp []CommentResponse) {
	taskIDs := make([]string, 0, len(resp))
	for i := range resp {
		if resp[i].AuthorType == "agent" && resp[i].SourceTaskID != nil {
			taskIDs = append(taskIDs, *resp[i].SourceTaskID)
		}
	}
	if len(taskIDs) == 0 {
		return
	}
	stamps := h.lookupRunTierStamps(ctx, workspaceID, taskIDs)
	for i := range resp {
		if resp[i].AuthorType != "agent" || resp[i].SourceTaskID == nil {
			continue
		}
		stamp, ok := stamps[*resp[i].SourceTaskID]
		if !ok {
			continue
		}
		applyCommentRunTier(&resp[i], stamp)
	}
}

// hydrateTimelineRunTiers is the TimelineEntry twin of hydrateCommentRunTiers.
func (h *Handler) hydrateTimelineRunTiers(ctx context.Context, workspaceID string, entries []TimelineEntry) {
	taskIDs := make([]string, 0, len(entries))
	for i := range entries {
		if entries[i].Type == "comment" && entries[i].ActorType == "agent" && entries[i].SourceTaskID != nil {
			taskIDs = append(taskIDs, *entries[i].SourceTaskID)
		}
	}
	if len(taskIDs) == 0 {
		return
	}
	stamps := h.lookupRunTierStamps(ctx, workspaceID, taskIDs)
	for i := range entries {
		if entries[i].Type != "comment" || entries[i].ActorType != "agent" || entries[i].SourceTaskID == nil {
			continue
		}
		stamp, ok := stamps[*entries[i].SourceTaskID]
		if !ok {
			continue
		}
		setRunTierPointers(&entries[i].SourceTierID, &entries[i].SourceTierName, &entries[i].SourceModelOverride, &entries[i].SourceRuntimeID, stamp)
	}
}

func applyCommentRunTier(resp *CommentResponse, stamp runTierStamp) {
	setRunTierPointers(&resp.SourceTierID, &resp.SourceTierName, &resp.SourceModelOverride, &resp.SourceRuntimeID, stamp)
}

// setRunTierPointers writes a stamp into optional response fields, leaving a
// pointer nil when the run has nothing to report so the payload stays small
// for legacy tasks.
func setRunTierPointers(tierID, tierName, modelOverride, runtimeID **string, stamp runTierStamp) {
	if stamp.TierID != "" {
		value := stamp.TierID
		*tierID = &value
	}
	if stamp.TierName != "" {
		value := stamp.TierName
		*tierName = &value
	}
	if stamp.ModelOverride != "" {
		value := stamp.ModelOverride
		*modelOverride = &value
	}
	if stamp.RuntimeID != "" {
		value := stamp.RuntimeID
		*runtimeID = &value
	}
}

// hydrateChatMessageRunTiers names the run behind each assistant turn. Only
// assistant rows carry a TaskID, and all of them are looked up in one batch
// per page.
func (h *Handler) hydrateChatMessageRunTiers(ctx context.Context, workspaceID string, resp []ChatMessageResponse) {
	taskIDs := make([]string, 0, len(resp))
	for i := range resp {
		if resp[i].Role == "assistant" && resp[i].TaskID != nil {
			taskIDs = append(taskIDs, *resp[i].TaskID)
		}
	}
	if len(taskIDs) == 0 {
		return
	}
	stamps := h.lookupRunTierStamps(ctx, workspaceID, taskIDs)
	for i := range resp {
		if resp[i].TaskID == nil {
			continue
		}
		stamp, ok := stamps[*resp[i].TaskID]
		if !ok {
			continue
		}
		setRunTierPointers(&resp[i].TierID, &resp[i].TierName, &resp[i].ModelOverride, &resp[i].RuntimeID, stamp)
	}
}

// hydratePendingChatTaskRunTier stamps the in-flight chat turn so the live
// working row can name its tier/model on a cold client.
func (h *Handler) hydratePendingChatTaskRunTier(ctx context.Context, workspaceID string, resp *PendingChatTaskResponse) {
	if resp == nil || resp.TaskID == "" {
		return
	}
	stamps := h.lookupRunTierStamps(ctx, workspaceID, []string{resp.TaskID})
	stamp, ok := stamps[resp.TaskID]
	if !ok {
		return
	}
	setRunTierPointers(&resp.TierID, &resp.TierName, &resp.ModelOverride, &resp.RuntimeID, stamp)
}
