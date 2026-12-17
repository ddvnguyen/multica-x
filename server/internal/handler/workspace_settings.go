package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mergeWorkspaceSettings applies a settings PATCH over the stored object:
// top-level keys merge, a JSON null removes the key, and keys the client did
// not send survive (M-1007). Older clients that echo the whole object are
// unaffected; a client that sends only the key it edits no longer clobbers
// the rest of workspace.settings.
func mergeWorkspaceSettings(stored, incoming map[string]any) map[string]any {
	merged := make(map[string]any, len(stored)+len(incoming))
	for key, value := range stored {
		merged[key] = value
	}
	for key, value := range incoming {
		if value == nil {
			delete(merged, key)
			continue
		}
		merged[key] = value
	}
	return merged
}

// normalizeBarrierClosingStatusesSetting validates the workspace's
// barrier_closing_statuses setting (M-1007) and returns the deduplicated key
// list. Every key must name an active issue status of the workspace; an
// unknown or archived key rejects the whole settings write.
func normalizeBarrierClosingStatusesSetting(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, incoming map[string]any) ([]string, error) {
	key := issuestatus.BarrierClosingStatusesKey
	raw, exists := incoming[key]
	if !exists || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of issue status keys", key)
	}
	keys := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		status, ok := item.(string)
		if !ok || strings.TrimSpace(status) == "" {
			return nil, fmt.Errorf("%s must be an array of issue status keys", key)
		}
		if _, dup := seen[status]; dup {
			continue
		}
		seen[status] = struct{}{}
		keys = append(keys, status)
	}
	if len(keys) == 0 {
		incoming[key] = []string{}
		return keys, nil
	}
	entries, err := q.ListIssueStatusEntries(ctx, db.ListIssueStatusEntriesParams{WorkspaceID: workspaceID, IncludeArchived: true})
	if err != nil {
		return nil, fmt.Errorf("validate %s: %w", key, err)
	}
	active := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if !entry.ArchivedAt.Valid {
			active[entry.Key] = struct{}{}
		}
	}
	for _, status := range keys {
		if _, ok := active[status]; !ok {
			return nil, fmt.Errorf("%s: unknown or archived issue status %q", key, status)
		}
	}
	incoming[key] = keys
	return keys, nil
}
