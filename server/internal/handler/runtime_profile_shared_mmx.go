package handler

import (
	"bytes"
	"context"
	"log/slog"
	"sort"
	"strings"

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

	// Adoption pass: among identical originals (same owner, daemon_id, name,
	// protocol family, command and fixed args) across the user's workspaces,
	// the oldest (created_at, id) is the source and the others are adopted as
	// copies. Never adopt a detached copy (not a source) or a
	// profile that already has copies; a row adopted here is marked as a copy
	// immediately so it cannot act as a source later in this same pass.
	type wsProfile struct {
		ws db.ListWorkspacesRow
		p  db.RuntimeProfile
	}
	var all []wsProfile
	for _, ws := range workspaces {
		profiles, err := h.Queries.ListRuntimeProfiles(ctx, ws.ID)
		if err != nil {
			continue
		}
		for _, p := range profiles {
			all = append(all, wsProfile{ws: ws, p: p})
		}
	}
	groups := map[string][]int{}
	for i, x := range all {
		p := x.p
		if !isSharedSource(p) {
			continue
		}
		if !p.CreatedBy.Valid || p.CreatedBy != userID {
			continue
		}
		key := sharedAdoptionKey(p)
		groups[key] = append(groups[key], i)
	}
	groupKeys := make([]string, 0, len(groups))
	for key := range groups {
		groupKeys = append(groupKeys, key)
	}
	sort.Strings(groupKeys)
	for _, key := range groupKeys {
		idxs := groups[key]
		if len(idxs) < 2 {
			continue
		}
		sort.SliceStable(idxs, func(a, b int) bool {
			ia, ib := idxs[a], idxs[b]
			if !all[ia].p.CreatedAt.Time.Equal(all[ib].p.CreatedAt.Time) {
				return all[ia].p.CreatedAt.Time.Before(all[ib].p.CreatedAt.Time)
			}
			return bytes.Compare(all[ia].p.ID.Bytes[:], all[ib].p.ID.Bytes[:]) < 0
		})
		source := all[idxs[0]].p
		for _, idx := range idxs[1:] {
			cand := all[idx].p
			if sharedProfileHasCopies(ctx, h, cand.ID) {
				continue
			}
			_, err := h.DB.Exec(ctx, `UPDATE runtime_profile SET source_profile_id = $1, is_shared_copy = TRUE, updated_at = now() WHERE id = $2`, source.ID, cand.ID)
			if err != nil {
				slog.Warn("shared runtime profile: adopt copy failed", "error", err)
				continue
			}
			all[idx].p.SourceProfileID = source.ID
			all[idx].p.IsSharedCopy = true
		}
	}

	// Collect source profiles per workspace (after adoption). Adopted rows are
	// copies now, so they are skipped as sources in this pass.
	type source struct {
		profile db.RuntimeProfile
		ws      db.ListWorkspacesRow
	}
	var sources []source
	for _, x := range all {
		if !isSharedSource(x.p) {
			continue
		}
		if !x.p.CreatedBy.Valid || x.p.CreatedBy != userID {
			continue
		}
		sources = append(sources, source{profile: x.p, ws: x.ws})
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

// sharedAdoptionKey groups originals that are the same custom runtime on the
// same machine: same owner, daemon, name, protocol family, command and fixed
// args.
func sharedAdoptionKey(p db.RuntimeProfile) string {
	daemon := ""
	if p.DaemonID.Valid {
		daemon = p.DaemonID.String
	}
	return strings.Join([]string{
		p.DisplayName,
		p.ProtocolFamily,
		p.CommandName,
		string(p.FixedArgs),
		daemon,
		uuidToString(p.CreatedBy),
	}, "\x00")
}

// sharedProfileHasCopies reports whether any profile already points at id as
// its source. On error it returns true so an uncertain row is never adopted.
func sharedProfileHasCopies(ctx context.Context, h *Handler, id pgtype.UUID) bool {
	var exists bool
	if err := h.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runtime_profile WHERE source_profile_id = $1)`, id).Scan(&exists); err != nil {
		slog.Warn("shared runtime profile: check existing copies failed", "error", err)
		return true
	}
	return exists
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

	// Name collision with a profile that is not a copy of this source (for
	// example different args or a different owner): never overwrite it. Leave
	// it untouched and log. Identical originals were adopted above.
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
