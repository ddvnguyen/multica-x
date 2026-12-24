package handler

import (
	"bytes"
	"context"
	"log/slog"
	"sort"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// sharedRuntimeProfileWorkspaces returns the workspaces the given user owns or
// administers. Copies are only ever propagated to those workspaces; a plain
// member gets nothing.
func sharedRuntimeProfileWorkspaces(ctx context.Context, h *Handler, userID pgtype.UUID) ([]db.ListWorkspacesRow, error) {
	rows, err := h.Queries.ListWorkspaces(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]db.ListWorkspacesRow, 0, len(rows))
	for _, r := range rows {
		if r.Role == "owner" || r.Role == "admin" {
			out = append(out, r)
		}
	}
	return out, nil
}

// isSharedSource reports whether a profile is a true original source: not a
// copy and not a detached copy.
func isSharedSource(p db.RuntimeProfile) bool {
	if p.IsSharedCopy {
		return false
	}
	return !p.SourceProfileID.Valid
}

// ensureSharedRuntimeProfiles propagates every original custom runtime profile
// owned by userID to every other workspace they own or administer. It also
// repairs already-existing copies. With the flag off it is a no-op.
func ensureSharedRuntimeProfiles(ctx context.Context, h *Handler, userID pgtype.UUID) {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return
	}
	workspaces, err := sharedRuntimeProfileWorkspaces(ctx, h, userID)
	if err != nil {
		slog.Warn("shared runtime profiles: list workspaces failed", "error", err)
		return
	}
	if len(workspaces) < 2 {
		return
	}

	// Adoption pass: among identical originals (same owner + daemon_id) across
	// the user's workspaces, the oldest (created_at, id) becomes the source
	// and the rest are adopted as copies. Never adopt a detached copy or a
	// profile that already has copies; skip a just-adopted row as a source.
	type wp struct {
		ws db.ListWorkspacesRow
		p  db.RuntimeProfile
	}
	var all []wp
	for _, ws := range workspaces {
		profiles, err := h.Queries.ListRuntimeProfiles(ctx, ws.ID)
		if err != nil {
			continue
		}
		for _, p := range profiles {
			if !isSharedSource(p) {
				continue
			}
			if !p.CreatedBy.Valid || p.CreatedBy != userID {
				continue
			}
			all = append(all, wp{ws: ws, p: p})
		}
	}
	groups := map[string][]wp{}
	for _, x := range all {
		key := x.p.DisplayName + "|" + x.p.ProtocolFamily + "|" + x.p.CommandName + "|" + x.p.DaemonID.String + "|" + x.p.CreatedBy.String()
		groups[key] = append(groups[key], x)
	}
	for _, g := range groups {
		if len(g) < 2 {
			continue
		}
		// find oldest
		order := make([]int, len(g))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool {
			ia, ib := order[a], order[b]
			if !g[ia].p.CreatedAt.Time.Equal(g[ib].p.CreatedAt.Time) {
				return g[ia].p.CreatedAt.Time.Before(g[ib].p.CreatedAt.Time)
			}
			return bytes.Compare(g[ia].p.ID.Bytes[:], g[ib].p.ID.Bytes[:]) < 0
		})
		sourceIdx := order[0]
		source := g[sourceIdx]
		for _, idx := range order[1:] {
			cand := g[idx]
			// skip if cand already has copies
			hasCopies := false
			for _, x := range all {
				if x.p.SourceProfileID.Valid && x.p.SourceProfileID == cand.p.ID {
					hasCopies = true
					break
				}
			}
			if hasCopies {
				continue
			}
			_, err := h.DB.Exec(ctx, `UPDATE runtime_profile SET source_profile_id = $1, is_shared_copy = TRUE, updated_at = now() WHERE id = $2`, source.p.ID, cand.p.ID)
			if err != nil {
				slog.Warn("shared runtime profile: adopt copy failed", "error", err)
			}
		}
	}

	// Collect source profiles per workspace (after adoption).
	type source struct {
		profile db.RuntimeProfile
		ws      db.ListWorkspacesRow
	}
	var sources []source
	for _, ws := range workspaces {
		profiles, err := h.Queries.ListRuntimeProfiles(ctx, ws.ID)
		if err != nil {
			continue
		}
		for _, p := range profiles {
			if !isSharedSource(p) {
				continue
			}
			if !p.CreatedBy.Valid || p.CreatedBy != userID {
				continue
			}
			sources = append(sources, source{profile: p, ws: ws})
		}
	}

	for _, src := range sources {
		for _, target := range workspaces {
			if target.ID == src.ws.ID {
				continue
			}
			syncSharedRuntimeProfileCopy(ctx, h, src.profile, target.ID, userID)
		}
	}
}

// syncSharedRuntimeProfileCopy ensures a copy of source exists in targetWS.
func syncSharedRuntimeProfileCopy(ctx context.Context, h *Handler, source db.RuntimeProfile, targetWS pgtype.UUID, userID pgtype.UUID) {
	targetProfiles, err := h.Queries.ListRuntimeProfiles(ctx, targetWS)
	if err != nil {
		return
	}
	// Match existing copy by source_profile_id first, then by name.
	var existing *db.RuntimeProfile
	for i := range targetProfiles {
		if targetProfiles[i].SourceProfileID.Valid && targetProfiles[i].SourceProfileID == source.ID {
			existing = &targetProfiles[i]
			break
		}
	}
	if existing == nil {
		for i := range targetProfiles {
			if targetProfiles[i].DisplayName == source.DisplayName {
				existing = &targetProfiles[i]
				break
			}
		}
	}

	if existing == nil {
		// Create a private copy.
		_, err := h.Queries.CreateRuntimeProfile(ctx, db.CreateRuntimeProfileParams{
			WorkspaceID:     targetWS,
			DaemonID:        source.DaemonID,
			DisplayName:     source.DisplayName,
			ProtocolFamily:  source.ProtocolFamily,
			RuntimeType:     source.RuntimeType,
			CommandName:     source.CommandName,
			Description:     source.Description,
			FixedArgs:       source.FixedArgs,
			Visibility:      "private",
			CreatedBy:       userID,
			Enabled:         source.Enabled,
			SourceProfileID: source.ID,
			IsSharedCopy:    true,
		})
		if err != nil {
			slog.Warn("shared runtime profile: create copy failed", "error", err, "display_name", source.DisplayName)
		}
		return
	}

	// If it is already a copy of this source, sync fields (only if they differ).
	if existing.SourceProfileID.Valid && existing.SourceProfileID == source.ID {
		if !sharedCopyFieldsEqual(*existing, source) {
			updateSharedRuntimeProfileCopy(ctx, h, existing.ID, source)
		}
		return
	}

	// Name collision: never adopt. Leave untouched and log.
	slog.Warn("shared runtime profile: name collision left untouched",
		"workspace_id", uuidToString(targetWS),
		"display_name", source.DisplayName)
}

// sharedCopyFieldsEqual reports whether a copy already matches its source.
func sharedCopyFieldsEqual(copy, source db.RuntimeProfile) bool {
	if copy.DisplayName != source.DisplayName {
		return false
	}
	if copy.ProtocolFamily != source.ProtocolFamily {
		return false
	}
	if copy.RuntimeType != source.RuntimeType {
		return false
	}
	if copy.CommandName != source.CommandName {
		return false
	}
	if copy.Description != source.Description {
		return false
	}
	if !bytes.Equal(copy.FixedArgs, source.FixedArgs) {
		return false
	}
	if copy.Enabled != source.Enabled {
		return false
	}
	if copy.DaemonID != source.DaemonID {
		return false
	}
	return true
}

// updateSharedRuntimeProfileCopy pushes source fields into a copy.
func updateSharedRuntimeProfileCopy(ctx context.Context, h *Handler, copyID pgtype.UUID, source db.RuntimeProfile) {
	_, err := h.DB.Exec(ctx, `
		UPDATE runtime_profile
		SET display_name = $1,
		    protocol_family = $2,
		    runtime_type = $3,
		    command_name = $4,
		    description = $5,
		    fixed_args = $6,
		    enabled = $7,
		    daemon_id = $8,
		    updated_at = now()
		WHERE id = $9
	`, source.DisplayName, source.ProtocolFamily, source.RuntimeType, source.CommandName,
		source.Description, source.FixedArgs, source.Enabled, source.DaemonID, copyID)
	if err != nil {
		slog.Warn("shared runtime profile: update copy failed", "error", err)
	}
}

// uuidToString helper already exists.