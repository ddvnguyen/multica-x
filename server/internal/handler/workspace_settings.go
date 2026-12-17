package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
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

// IssueCreateFormKey is the workspace.settings key holding the ordered list of
// custom properties shown on the manual new-issue form (M-1007).
const IssueCreateFormKey = "issue_create_form"

// normalizeIssueCreateFormSetting validates issue_create_form and returns the
// normalized ordered entries [{property_id, required}]. Every property id must
// name an active property of the workspace and appear once; absent, null or an
// empty array means the default form (all active properties in the overflow
// menu, none required).
func normalizeIssueCreateFormSetting(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, incoming map[string]any) ([]map[string]any, error) {
	key := IssueCreateFormKey
	raw, exists := incoming[key]
	if !exists || raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of {property_id, required} entries", key)
	}
	fields := make([]map[string]any, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be an array of {property_id, required} entries", key)
		}
		propertyID, ok := entry["property_id"].(string)
		if !ok || strings.TrimSpace(propertyID) == "" {
			return nil, fmt.Errorf("%s: property_id is required", key)
		}
		id, err := uuid.Parse(propertyID)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid property_id %q", key, propertyID)
		}
		if _, dup := seen[id.String()]; dup {
			return nil, fmt.Errorf("%s: duplicate property_id %q", key, propertyID)
		}
		seen[id.String()] = struct{}{}
		required := false
		if rawRequired, present := entry["required"]; present && rawRequired != nil {
			value, ok := rawRequired.(bool)
			if !ok {
				return nil, fmt.Errorf("%s: required must be a boolean", key)
			}
			required = value
		}
		fields = append(fields, map[string]any{"property_id": id.String(), "required": required})
	}
	if len(fields) > 0 {
		entries, err := q.ListIssueProperties(ctx, db.ListIssuePropertiesParams{WorkspaceID: workspaceID, IncludeArchived: true})
		if err != nil {
			return nil, fmt.Errorf("validate %s: %w", key, err)
		}
		active := make(map[string]struct{}, len(entries))
		for _, property := range entries {
			if !property.ArchivedAt.Valid {
				active[uuidToString(property.ID)] = struct{}{}
			}
		}
		for _, field := range fields {
			propertyID := field["property_id"].(string)
			if _, ok := active[propertyID]; !ok {
				return nil, fmt.Errorf("%s: unknown or archived property %q", key, propertyID)
			}
		}
	}
	incoming[key] = fields
	return fields, nil
}
