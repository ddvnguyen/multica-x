package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// workspaceConfigLinkSource reports whether sourceWS is allowed to be a source:
// it must not itself be linked (no chains).
func workspaceConfigLinkSourceAllowed(ctx context.Context, h *Handler, sourceWS pgtype.UUID) bool {
	// source must not itself be linked (no chains)
	if _, err := h.Queries.GetWorkspaceConfigLink(ctx, sourceWS); err == nil {
		return false
	}
	return true
}

// translateRuntimeIDForWorkspace maps a runtime profile id from the source
// workspace to the corresponding profile in the target workspace, using the
// source_profile_id link created by S1. Returns an invalid UUID when no match
// is found (the member is left unbound).
func translateRuntimeIDForWorkspace(ctx context.Context, h *Handler, sourceRuntimeID pgtype.UUID, targetWS pgtype.UUID) pgtype.UUID {
	if !sourceRuntimeID.Valid {
		return pgtype.UUID{}
	}
	profiles, err := h.Queries.ListRuntimeProfiles(ctx, targetWS)
	if err != nil {
		return pgtype.UUID{}
	}
	for _, p := range profiles {
		if p.SourceProfileID.Valid && p.SourceProfileID == sourceRuntimeID {
			return p.ID
		}
	}
	// Fallback: match by display name.
	src, err := h.Queries.GetRuntimeProfile(ctx, sourceRuntimeID)
	if err != nil {
		return pgtype.UUID{}
	}
	for _, p := range profiles {
		if p.DisplayName == src.DisplayName {
			return p.ID
		}
	}
	return pgtype.UUID{}
}

// translateAgentRuntime maps an agent_runtime id from the source workspace to
// the corresponding runtime in the target workspace, matching by owner +
// machine (daemon_id) + provider (and profile_id when set). Returns an
// invalid UUID when no match is found (member left unbound).
func translateAgentRuntime(ctx context.Context, h *Handler, sourceRuntimeID pgtype.UUID, targetWS pgtype.UUID) pgtype.UUID {
	if !sourceRuntimeID.Valid {
		return pgtype.UUID{}
	}
	src, err := h.Queries.GetAgentRuntime(ctx, sourceRuntimeID)
	if err != nil {
		return pgtype.UUID{}
	}
	targets, err := h.Queries.ListAgentRuntimes(ctx, targetWS)
	if err != nil {
		return pgtype.UUID{}
	}
	for _, t := range targets {
		if t.DaemonID != src.DaemonID {
			continue
		}
		if t.Provider != src.Provider {
			continue
		}
		if src.OwnerID.Valid && t.OwnerID != src.OwnerID {
			continue
		}
		if src.ProfileID.Valid {
			if !t.ProfileID.Valid || t.ProfileID != src.ProfileID {
				continue
			}
		} else {
			if t.ProfileID.Valid {
				continue
			}
		}
		return t.ID
	}
	return pgtype.UUID{}
}

// syncTierRoleRegistry copies the source workspace's tier_role registry rows
// into the target workspace. Idempotent: existing copies are matched by
// source_role_id and updated in place; name collisions are skipped by default.
func syncTierRoleRegistry(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	srcRoles, err := h.Queries.ListTierRolesByWorkspace(ctx, sourceWS)
	if err != nil {
		slog.Warn("sync tier roles: list source failed", "error", err)
		return err
	}
	tgtRoles, err := h.Queries.ListTierRolesByWorkspace(ctx, targetWS)
	if err != nil {
		slog.Warn("sync tier roles: list target failed", "error", err)
		return err
	}
	tgtBySource := map[string]db.TierRole{}
	tgtByName := map[string]db.TierRole{}
	for _, r := range tgtRoles {
		if r.SourceRoleID.Valid {
			tgtBySource[r.SourceRoleID.String()] = r
		}
		tgtByName[strings.ToLower(r.Key)] = r
	}
	for _, sr := range srcRoles {
		if existing, ok := tgtBySource[sr.ID.String()]; ok {
			if existing.Key != sr.Key || existing.Position != sr.Position {
				_, _ = h.DB.Exec(ctx, `UPDATE tier_role SET key = $1, position = $2 WHERE id = $3`, sr.Key, sr.Position, existing.ID)
			}
			continue
		}
		if _, ok := tgtByName[strings.ToLower(sr.Key)]; ok {
			// name collision with a non-copy (or a different source): skip
			// by default.
			continue
		}
		_, err := h.Queries.CreateTierRole(ctx, db.CreateTierRoleParams{
			WorkspaceID:  targetWS,
			Key:          sr.Key,
			Position:     sr.Position,
			SourceRoleID: sr.ID,
		})
		if err != nil {
			slog.Warn("sync tier roles: create copy failed", "error", err, "key", sr.Key)
		}
	}
	return nil
}

// syncTierMembers copies members from a source tier into a target tier id.
// Members are matched by position; missing ones created, extras removed.
func syncTierMembers(ctx context.Context, h *Handler, sourceTierID, targetTierID pgtype.UUID, targetWS pgtype.UUID) {
	srcMembers, err := h.Queries.ListModelTierMembers(ctx, sourceTierID)
	if err != nil {
		slog.Warn("sync tier members: list source failed", "error", err)
		return
	}
	tgtMembers, err := h.Queries.ListModelTierMembers(ctx, targetTierID)
	if err != nil {
		slog.Warn("sync tier members: list target failed", "error", err)
		return
	}
	// index target members by position
	tgtByPos := map[int32]db.ModelTierMember{}
	for _, m := range tgtMembers {
		tgtByPos[m.Position] = m
	}
	seenPos := map[int32]bool{}
	for _, sm := range srcMembers {
		seenPos[sm.Position] = true
		runtimeID := translateAgentRuntime(ctx, h, sm.RuntimeID, targetWS)
		if existing, ok := tgtByPos[sm.Position]; ok {
			// only update on difference
			needs := existing.Provider != sm.Provider || existing.Model != sm.Model ||
				existing.Enabled != sm.Enabled || existing.ProviderSlots != sm.ProviderSlots ||
				existing.ResumeConcurrency != sm.ResumeConcurrency ||
				existing.ThinkingLevel != sm.ThinkingLevel ||
				!existing.RuntimeID.Valid && runtimeID.Valid ||
				existing.RuntimeID.Valid && !runtimeID.Valid ||
				(existing.RuntimeID.Valid && runtimeID.Valid && existing.RuntimeID != runtimeID)
			if !needs {
				continue
			}
			_, _ = h.DB.Exec(ctx, `
				UPDATE model_tier_member
				SET provider = $1, model = $2, thinking_level = $3, runtime_id = $4,
				    provider_slots = $5, resume_concurrency = $6, enabled = $7, updated_at = now()
				WHERE id = $8
			`, sm.Provider, sm.Model, sm.ThinkingLevel, runtimeID, sm.ProviderSlots, sm.ResumeConcurrency, sm.Enabled, existing.ID)
			continue
		}
		_, err := h.Queries.CreateModelTierMember(ctx, db.CreateModelTierMemberParams{
			TierID:            targetTierID,
			Position:          sm.Position,
			Provider:          sm.Provider,
			Model:             sm.Model,
			ThinkingLevel:     sm.ThinkingLevel,
			RuntimeID:         runtimeID,
			ProviderSlots:     sm.ProviderSlots,
			ResumeConcurrency: sm.ResumeConcurrency,
			CooldownUntil:     sm.CooldownUntil,
			Enabled:           sm.Enabled,
		})
		if err != nil {
			slog.Warn("sync tier members: create failed", "error", err)
		}
	}
	// remove extra target members
	for _, tm := range tgtMembers {
		if !seenPos[tm.Position] {
			_ = h.Queries.DeleteModelTierMember(ctx, tm.ID)
		}
	}
}

// syncTierRoleRows copies per-tier role idx rows from source tier to target tier.
func syncTierRoleRowsForTier(ctx context.Context, h *Handler, sourceTierID, targetTierID pgtype.UUID, targetWS pgtype.UUID) {
	srcRows, err := h.Queries.ListModelTierRolesByTier(ctx, sourceTierID)
	if err != nil {
		return
	}
	for _, sr := range srcRows {
		_, _ = h.Queries.UpsertModelTierRole(ctx, db.UpsertModelTierRoleParams{
			WorkspaceID: targetWS,
			TierID:      targetTierID,
			Role:        sr.Role,
			Idx:         sr.Idx,
		})
		_, _ = h.DB.Exec(ctx, `UPDATE model_tier_role SET auto_pick = $1, min_difficulty = $2 WHERE tier_id = $3 AND role = $4`,
			sr.AutoPick, sr.MinDifficulty, targetTierID, sr.Role)
	}
	// delete role rows in target not in source
	tgtRows, err := h.Queries.ListModelTierRolesByTier(ctx, targetTierID)
	if err != nil {
		return
	}
	srcRoleSet := map[string]bool{}
	for _, sr := range srcRows {
		srcRoleSet[sr.Role] = true
	}
	for _, tr := range tgtRows {
		if !srcRoleSet[tr.Role] {
			_, _ = h.DB.Exec(ctx, `DELETE FROM model_tier_role WHERE tier_id = $1 AND role = $2`, targetTierID, tr.Role)
		}
	}
}

// syncModelTiers copies the source workspace's model tiers (with members and
// role rows) into the target workspace. Idempotent.
func syncModelTiers(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	srcTiers, err := h.Queries.ListModelTiers(ctx, sourceWS)
	if err != nil {
		slog.Warn("sync tiers: list source failed", "error", err)
		return err
	}
	tgtTiers, err := h.Queries.ListModelTiers(ctx, targetWS)
	if err != nil {
		slog.Warn("sync tiers: list target failed", "error", err)
		return err
	}
	tgtBySource := map[string]db.ModelTier{}
	tgtByName := map[string]db.ModelTier{}
	for _, t := range tgtTiers {
		if t.SourceTierID.Valid {
			tgtBySource[t.SourceTierID.String()] = t
		}
		tgtByName[strings.ToLower(t.Name)] = t
	}
	srcIDSet := map[string]bool{}
	for _, st := range srcTiers {
		srcIDSet[st.ID.String()] = true
		// translate runtime_id
		runtimeID := translateAgentRuntime(ctx, h, st.RuntimeID, targetWS)
		if existing, ok := tgtBySource[st.ID.String()]; ok {
			// Only update when something actually changed (idempotent: no
			// updated_at bump on a no-op second sync).
			needs := existing.Name != st.Name || existing.Idx != st.Idx ||
				existing.Provider != st.Provider || existing.Model != st.Model ||
				existing.Enabled != st.Enabled || existing.ManualOnly != st.ManualOnly ||
				existing.AutoPick != st.AutoPick || existing.CtxMaxTokens != st.CtxMaxTokens ||
				existing.CompactAtPct != st.CompactAtPct || existing.AllowFallback != st.AllowFallback ||
				existing.CostModel != st.CostModel || existing.QuotaKind != st.QuotaKind ||
				existing.IsFree != st.IsFree || existing.ThinkingLevel != st.ThinkingLevel ||
				existing.ServiceTier != st.ServiceTier || existing.Quality != st.Quality ||
				existing.ProviderSlots != st.ProviderSlots || existing.FirstOutputTimeoutSec != st.FirstOutputTimeoutSec ||
				existing.ContextCeilingTokens != st.ContextCeilingTokens || existing.Cost != st.Cost ||
				string(existing.CustomArgs) != string(st.CustomArgs) ||
				string(existing.CostConfig) != string(st.CostConfig) ||
				!stringSliceEqual(existing.Roles, st.Roles) ||
				!stringSliceEqual(existing.QuotaKinds, st.QuotaKinds) ||
				!existing.RuntimeID.Valid && runtimeID.Valid ||
				existing.RuntimeID.Valid && !runtimeID.Valid ||
				(existing.RuntimeID.Valid && runtimeID.Valid && existing.RuntimeID != runtimeID)
			if !needs {
				syncTierMembers(ctx, h, st.ID, existing.ID, targetWS)
				syncTierRoleRowsForTier(ctx, h, st.ID, existing.ID, targetWS)
				continue
			}
			// update fields
			_, _ = h.DB.Exec(ctx, `
				UPDATE model_tier
				SET name = $1, idx = $2, runtime_id = $3, provider = $4, model = $5,
				    thinking_level = $6, service_tier = $7, cost = $8, quality = $9,
				    provider_slots = $10, enabled = $11, roles = $12, manual_only = $13,
				    quota_kind = $14, is_free = $15, auto_pick = $16, quota_kinds = $17,
				    ctx_max_tokens = $18, compact_at_pct = $19, custom_args = $20,
				    allow_fallback = $21, context_ceiling_tokens = $22, cost_model = $23,
				    cost_config = $24, first_output_timeout_sec = $25, updated_at = now()
				WHERE id = $26
			`, st.Name, st.Idx, runtimeID, st.Provider, st.Model, st.ThinkingLevel,
				st.ServiceTier, st.Cost, st.Quality, st.ProviderSlots, st.Enabled,
				st.Roles, st.ManualOnly, st.QuotaKind, st.IsFree, st.AutoPick,
				st.QuotaKinds, st.CtxMaxTokens, st.CompactAtPct, st.CustomArgs,
				st.AllowFallback, st.ContextCeilingTokens, st.CostModel, st.CostConfig,
				st.FirstOutputTimeoutSec, existing.ID)
			syncTierMembers(ctx, h, st.ID, existing.ID, targetWS)
			syncTierRoleRowsForTier(ctx, h, st.ID, existing.ID, targetWS)
			continue
		}
		if _, ok := tgtByName[strings.ToLower(st.Name)]; ok {
			// name collision with a non-copy: skip by default
			continue
		}
		// create copy
		row, err := h.Queries.CreateModelTier(ctx, db.CreateModelTierParams{
			WorkspaceID:           targetWS,
			Name:                  st.Name,
			Idx:                   st.Idx,
			RuntimeID:             runtimeID,
			Provider:              st.Provider,
			Model:                 st.Model,
			ThinkingLevel:         st.ThinkingLevel,
			ServiceTier:           st.ServiceTier,
			Cost:                  st.Cost,
			Quality:               st.Quality,
			ProviderSlots:         st.ProviderSlots,
			Enabled:               st.Enabled,
			Roles:                 st.Roles,
			ManualOnly:            pgtype.Bool{Bool: st.ManualOnly, Valid: true},
			QuotaKind:             pgtype.Text{String: st.QuotaKind, Valid: true},
			IsFree:                pgtype.Bool{Bool: st.IsFree, Valid: true},
			AutoPick:              pgtype.Bool{Bool: st.AutoPick, Valid: true},
			QuotaKinds:            st.QuotaKinds,
			CtxMaxTokens:          pgtype.Int4{Int32: st.CtxMaxTokens, Valid: true},
			CompactAtPct:          pgtype.Int4{Int32: st.CompactAtPct, Valid: true},
			CustomArgs:            st.CustomArgs,
			AllowFallback:         pgtype.Bool{Bool: st.AllowFallback, Valid: true},
			ContextCeilingTokens:  st.ContextCeilingTokens,
			CostModel:             pgtype.Text{String: st.CostModel, Valid: true},
			CostConfig:            st.CostConfig,
			FirstOutputTimeoutSec: st.FirstOutputTimeoutSec,
			SourceTierID:          st.ID,
		})
		if err != nil {
			slog.Warn("sync tiers: create copy failed", "error", err, "name", st.Name)
			continue
		}
		syncTierMembers(ctx, h, st.ID, row.ID, targetWS)
		syncTierRoleRowsForTier(ctx, h, st.ID, row.ID, targetWS)
	}
	// disable copies whose source was deleted
	for _, t := range tgtTiers {
		if !t.SourceTierID.Valid {
			continue
		}
		if srcIDSet[t.SourceTierID.String()] {
			continue
		}
		_, _ = h.DB.Exec(ctx, `UPDATE model_tier SET enabled = FALSE, updated_at = now() WHERE id = $1`, t.ID)
	}
	return nil
}

// syncWorkspaceConfig performs a full idempotent sync from sourceWS to targetWS.
func syncWorkspaceConfig(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return nil
	}
	if err := syncTierRoleRegistry(ctx, h, sourceWS, targetWS); err != nil {
		return err
	}
	if err := syncModelTiers(ctx, h, sourceWS, targetWS); err != nil {
		return err
	}
	return nil
}

// CreateWorkspaceConfigLinkHandler links target workspace (URL id) to source.
func (h *Handler) CreateWorkspaceConfigLink(w http.ResponseWriter, r *http.Request) {
	if !featureflags.MmxSharedConfigEnabled(r.Context(), h.FeatureFlags) {
		writeError(w, http.StatusNotFound, "shared config disabled")
		return
	}
	workspaceID := strings.TrimSpace(chi.URLParam(r, "id"))
	caller, ok := h.requireWorkspaceRole(w, r, workspaceID, "workspace not found", "owner", "admin")
	if !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	var in struct {
		SourceWorkspaceID string `json:"source_workspace_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	srcWS := strings.TrimSpace(in.SourceWorkspaceID)
	srcUUID, ok := parseUUIDOrBadRequest(w, srcWS, "source workspace id")
	if !ok {
		return
	}
	if srcWS == workspaceID {
		writeError(w, http.StatusBadRequest, "cannot link a workspace to itself")
		return
	}
	srcCaller, ok := h.requireWorkspaceRole(w, r, srcWS, "source workspace not found", "owner", "admin")
	if !ok {
		return
	}
	_ = srcCaller
	// D6: caller must own runtimes in both workspaces.
	if !callerOwnsRuntime(r, h, wsUUID, caller.UserID) || !callerOwnsRuntime(r, h, srcUUID, caller.UserID) {
		writeError(w, http.StatusForbidden, "runtime ownership required")
		return
	}
	if !workspaceConfigLinkSourceAllowed(r.Context(), h, srcUUID) {
		writeError(w, http.StatusConflict, "source workspace is itself linked (no chains)")
		return
	}

	// target must not already be a source for another workspace (no chains)
	links, err := h.Queries.GetWorkspaceConfigLinkBySource(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
		return
	}
	if len(links) > 0 {
		writeError(w, http.StatusConflict, "workspace is already a source for another workspace")
		return
	}

	// detach old copies only if re-linking to a different source
	if existing, err := h.Queries.GetWorkspaceConfigLink(r.Context(), wsUUID); err == nil {
		if existing.SourceWorkspaceID == srcUUID {
			// same source: just re-sync, do not detach
			if err := syncWorkspaceConfigTx(r.Context(), h, srcUUID, wsUUID); err != nil {
				writeError(w, http.StatusInternalServerError, "sync failed")
				return
			}
			writeJSON(w, http.StatusOK, existing)
			return
		}
		detachCopies(r.Context(), h, existing.SourceWorkspaceID, wsUUID)
		_, _ = h.Queries.DeleteWorkspaceConfigLink(r.Context(), wsUUID)
	}
	row, err := h.Queries.CreateWorkspaceConfigLink(r.Context(), db.CreateWorkspaceConfigLinkParams{
		WorkspaceID:       wsUUID,
		SourceWorkspaceID: srcUUID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
		return
	}
	if err := syncWorkspaceConfigTx(r.Context(), h, srcUUID, wsUUID); err != nil {
		writeError(w, http.StatusInternalServerError, "sync failed")
		return
	}
	writeJSON(w, http.StatusOK, row)
}

// DeleteWorkspaceConfigLink unlinks; copies stay editable.
func (h *Handler) DeleteWorkspaceConfigLink(w http.ResponseWriter, r *http.Request) {
	if !featureflags.MmxSharedConfigEnabled(r.Context(), h.FeatureFlags) {
		writeError(w, http.StatusNotFound, "shared config disabled")
		return
	}
	workspaceID := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, ok := h.requireWorkspaceRole(w, r, workspaceID, "workspace not found", "owner", "admin"); !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	if existing, err := h.Queries.GetWorkspaceConfigLink(r.Context(), wsUUID); err == nil {
		detachCopies(r.Context(), h, existing.SourceWorkspaceID, wsUUID)
	}
	_, _ = h.Queries.DeleteWorkspaceConfigLink(r.Context(), wsUUID)
	w.WriteHeader(http.StatusNoContent)
}

// GetWorkspaceConfigLink returns the link for a workspace.
func (h *Handler) GetWorkspaceConfigLink(w http.ResponseWriter, r *http.Request) {
	if !featureflags.MmxSharedConfigEnabled(r.Context(), h.FeatureFlags) {
		writeError(w, http.StatusNotFound, "shared config disabled")
		return
	}
	workspaceID := strings.TrimSpace(chi.URLParam(r, "id"))
	if _, ok := h.requireWorkspaceMember(w, r, workspaceID, "workspace not found"); !ok {
		return
	}
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "workspace id")
	if !ok {
		return
	}
	row, err := h.Queries.GetWorkspaceConfigLink(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusNotFound, "no link")
		return
	}
	writeJSON(w, http.StatusOK, row)
}

// linkedWorkspacesForSource returns workspaces that link to sourceWS.
func linkedWorkspacesForSource(ctx context.Context, h *Handler, sourceWS pgtype.UUID) []pgtype.UUID {
	rows, err := h.Queries.GetWorkspaceConfigLinkBySource(ctx, sourceWS)
	if err != nil {
		return nil
	}
	out := make([]pgtype.UUID, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.WorkspaceID)
	}
	return out
}

// syncLinkedWorkspaces syncs all workspaces linked to sourceWS.
func syncLinkedWorkspaces(ctx context.Context, h *Handler, sourceWS pgtype.UUID) {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return
	}
	for _, target := range linkedWorkspacesForSource(ctx, h, sourceWS) {
		syncWorkspaceConfig(ctx, h, sourceWS, target)
	}
}

func callerOwnsRuntime(r *http.Request, h *Handler, ws pgtype.UUID, userID pgtype.UUID) bool {
	rts, err := h.Queries.ListAgentRuntimes(r.Context(), ws)
	if err != nil {
		return false
	}
	for _, rt := range rts {
		if rt.OwnerID.Valid && rt.OwnerID == userID {
			return true
		}
	}
	return false
}

func detachCopies(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) {
	_, _ = h.DB.Exec(ctx, `UPDATE model_tier SET source_tier_id = NULL, updated_at = now() WHERE workspace_id = $1 AND source_tier_id IS NOT NULL`, targetWS)
	_, _ = h.DB.Exec(ctx, `UPDATE tier_role SET source_role_id = NULL WHERE workspace_id = $1 AND source_role_id IS NOT NULL`, targetWS)
}

// syncWorkspaceConfigTx wraps sync in error return (best-effort tx not enforced at DB level).
func syncWorkspaceConfigTx(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	return syncWorkspaceConfig(ctx, h, sourceWS, targetWS)
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
