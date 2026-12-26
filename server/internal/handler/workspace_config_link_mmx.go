package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// syncOptions carries per-sync decisions such as adopt-on-collision (D5).
type syncOptions struct {
	AdoptTiers  map[string]bool
	AdoptRoles  map[string]bool
	AdoptAgents map[string]bool
	AdoptSkills map[string]bool
}

type syncOptionsKey struct{}

func syncOptionsFromContext(ctx context.Context) syncOptions {
	v, _ := ctx.Value(syncOptionsKey{}).(syncOptions)
	if v.AdoptTiers == nil {
		v.AdoptTiers = map[string]bool{}
	}
	if v.AdoptRoles == nil {
		v.AdoptRoles = map[string]bool{}
	}
	if v.AdoptAgents == nil {
		v.AdoptAgents = map[string]bool{}
	}
	if v.AdoptSkills == nil {
		v.AdoptSkills = map[string]bool{}
	}
	return v
}

func withSyncOptions(ctx context.Context, opts syncOptions) context.Context {
	if opts.AdoptTiers == nil {
		opts.AdoptTiers = map[string]bool{}
	}
	if opts.AdoptRoles == nil {
		opts.AdoptRoles = map[string]bool{}
	}
	if opts.AdoptAgents == nil {
		opts.AdoptAgents = map[string]bool{}
	}
	if opts.AdoptSkills == nil {
		opts.AdoptSkills = map[string]bool{}
	}
	return context.WithValue(ctx, syncOptionsKey{}, opts)
}

// workspaceConfigLinkSource reports whether sourceWS is allowed to be a source:
// it must not itself be linked (no chains).
func workspaceConfigLinkSourceAllowed(ctx context.Context, h *Handler, sourceWS pgtype.UUID) bool {
	if _, err := h.Queries.GetWorkspaceConfigLink(ctx, sourceWS); err == nil {
		return false
	}
	return true
}

// translateRuntimeIDForWorkspace maps a runtime profile id from the source
// workspace to the corresponding profile in the target workspace.
func translateRuntimeIDForWorkspace(ctx context.Context, qtx *db.Queries, sourceRuntimeID pgtype.UUID, targetWS pgtype.UUID) pgtype.UUID {
	if !sourceRuntimeID.Valid {
		return pgtype.UUID{}
	}
	profiles, err := qtx.ListRuntimeProfiles(ctx, targetWS)
	if err != nil {
		return pgtype.UUID{}
	}
	for _, p := range profiles {
		if p.SourceProfileID.Valid && p.SourceProfileID == sourceRuntimeID {
			return p.ID
		}
	}
	src, err := qtx.GetRuntimeProfile(ctx, sourceRuntimeID)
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
// the corresponding runtime in the target workspace.
func translateAgentRuntime(ctx context.Context, qtx *db.Queries, sourceRuntimeID pgtype.UUID, targetWS pgtype.UUID) pgtype.UUID {
	if !sourceRuntimeID.Valid {
		return pgtype.UUID{}
	}
	src, err := qtx.GetAgentRuntime(ctx, sourceRuntimeID)
	if err != nil {
		return pgtype.UUID{}
	}
	targets, err := qtx.ListAgentRuntimes(ctx, targetWS)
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

// syncTierRoleRegistry copies the source workspace's tier_role registry rows.
func syncTierRoleRegistry(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	srcRoles, err := qtx.ListTierRolesByWorkspace(ctx, sourceWS)
	if err != nil {
		slog.Warn("sync tier roles: list source failed", "error", err)
		return err
	}
	tgtRoles, err := qtx.ListTierRolesByWorkspace(ctx, targetWS)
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
			newKey := sr.Key
			if !strings.EqualFold(newKey, existing.Key) {
				collision := false
				for _, r := range tgtRoles {
					if r.ID == existing.ID {
						continue
					}
					if strings.EqualFold(r.Key, newKey) {
						collision = true
						break
					}
				}
				if collision {
					newKey = existing.Key
					slog.Warn("sync tier roles: rename collision, keeping old key", "key", sr.Key)
				}
			}
			if existing.Key != newKey || existing.Position != sr.Position {
				_, _ = tx.Exec(ctx, `UPDATE tier_role SET key = $1, position = $2 WHERE id = $3`, newKey, sr.Position, existing.ID)
			}
			continue
		}
		if existing, ok := tgtByName[strings.ToLower(sr.Key)]; ok {
			if !opts.AdoptRoles[strings.ToLower(sr.Key)] {
				continue
			}
			_, _ = tx.Exec(ctx, `UPDATE tier_role SET source_role_id = $1 WHERE id = $2`, sr.ID, existing.ID)
			if existing.Position != sr.Position {
				_, _ = tx.Exec(ctx, `UPDATE tier_role SET position = $1 WHERE id = $2`, sr.Position, existing.ID)
			}
			continue
		}
		_, err := qtx.CreateTierRole(ctx, db.CreateTierRoleParams{
			WorkspaceID:  targetWS,
			Key:          sr.Key,
			Position:     sr.Position,
			SourceRoleID: sr.ID,
		})
		if err != nil {
			slog.Warn("sync tier roles: create copy failed", "error", err, "key", sr.Key)
			return err
		}
	}
	return nil
}

// syncTierMembers copies members from a source tier into a target tier id.
func syncTierMembers(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceTierID, targetTierID pgtype.UUID, targetWS pgtype.UUID) {
	srcMembers, err := qtx.ListModelTierMembers(ctx, sourceTierID)
	if err != nil {
		slog.Warn("sync tier members: list source failed", "error", err)
		return
	}
	tgtMembers, err := qtx.ListModelTierMembers(ctx, targetTierID)
	if err != nil {
		slog.Warn("sync tier members: list target failed", "error", err)
		return
	}
	tgtByPos := map[int32]db.ModelTierMember{}
	for _, m := range tgtMembers {
		tgtByPos[m.Position] = m
	}
	seenPos := map[int32]bool{}
	for _, sm := range srcMembers {
		seenPos[sm.Position] = true
		runtimeID := translateAgentRuntime(ctx, qtx, sm.RuntimeID, targetWS)
		if existing, ok := tgtByPos[sm.Position]; ok {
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
			_, _ = tx.Exec(ctx, `
				UPDATE model_tier_member
				SET provider = $1, model = $2, thinking_level = $3, runtime_id = $4,
				    provider_slots = $5, resume_concurrency = $6, enabled = $7, updated_at = now()
				WHERE id = $8
			`, sm.Provider, sm.Model, sm.ThinkingLevel, runtimeID, sm.ProviderSlots, sm.ResumeConcurrency, sm.Enabled, existing.ID)
			continue
		}
		_, err := qtx.CreateModelTierMember(ctx, db.CreateModelTierMemberParams{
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
	for _, tm := range tgtMembers {
		if !seenPos[tm.Position] {
			_ = qtx.DeleteModelTierMember(ctx, tm.ID)
		}
	}
}

// syncTierRoleRowsForTier copies per-tier role idx rows from source tier to target tier.
func syncTierRoleRowsForTier(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceTierID, targetTierID pgtype.UUID, targetWS pgtype.UUID) {
	srcRows, err := qtx.ListModelTierRolesByTier(ctx, sourceTierID)
	if err != nil {
		return
	}
	for _, sr := range srcRows {
		_, _ = qtx.UpsertModelTierRole(ctx, db.UpsertModelTierRoleParams{
			WorkspaceID: targetWS,
			TierID:      targetTierID,
			Role:        sr.Role,
			Idx:         sr.Idx,
		})
		_, _ = tx.Exec(ctx, `UPDATE model_tier_role SET auto_pick = $1, min_difficulty = $2 WHERE tier_id = $3 AND role = $4`,
			sr.AutoPick, sr.MinDifficulty, targetTierID, sr.Role)
	}
	tgtRows, err := qtx.ListModelTierRolesByTier(ctx, targetTierID)
	if err != nil {
		return
	}
	srcRoleSet := map[string]bool{}
	for _, sr := range srcRows {
		srcRoleSet[sr.Role] = true
	}
	for _, tr := range tgtRows {
		if !srcRoleSet[tr.Role] {
			_, _ = tx.Exec(ctx, `DELETE FROM model_tier_role WHERE tier_id = $1 AND role = $2`, targetTierID, tr.Role)
		}
	}
}

// syncModelTiers copies the source workspace's model tiers.
func syncModelTiers(ctx context.Context, qtx *db.Queries, tx pgx.Tx, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	srcTiers, err := qtx.ListModelTiers(ctx, sourceWS)
	if err != nil {
		slog.Warn("sync tiers: list source failed", "error", err)
		return err
	}
	tgtTiers, err := qtx.ListModelTiers(ctx, targetWS)
	if err != nil {
		slog.Warn("sync tiers: list target failed", "error", err)
		return err
	}
	// Pre-pass: free up names for swapped renames among managed copies so that
	// two source tiers swapping names can converge. Build the set of managed
	// copies that are being renamed, then rename any colliding copy to a temp
	// name only when the blocker itself is moving. A temp name must never
	// survive a sync: it is dropped below if its target is held by a tier that
	// is not moving.
	movers := map[string]string{} // target tier id -> wanted source name
	for _, t := range tgtTiers {
		if !t.SourceTierID.Valid {
			continue
		}
		for _, st := range srcTiers {
			if st.ID.String() != t.SourceTierID.String() {
				continue
			}
			if strings.EqualFold(st.Name, t.Name) {
				continue
			}
			movers[t.ID.String()] = st.Name
		}
	}
	// drop moves whose target name is held by a tier that is not moving
	for changed := true; changed; {
		changed = false
		for id, want := range movers {
			for _, t := range tgtTiers {
				if _, moving := movers[t.ID.String()]; moving {
					continue
				}
				if strings.EqualFold(t.Name, want) {
					delete(movers, id)
					changed = true
					break
				}
			}
		}
	}
	for i := range tgtTiers {
		t := &tgtTiers[i]
		if _, ok := movers[t.ID.String()]; !ok {
			continue
		}
		tmp := t.Name + "__tmp__" + t.ID.String()[:8]
		if _, err := tx.Exec(ctx, `UPDATE model_tier SET name = $1, updated_at = now() WHERE id = $2`, tmp, t.ID); err != nil {
			return err
		}
		t.Name = tmp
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
		runtimeID := translateAgentRuntime(ctx, qtx, st.RuntimeID, targetWS)
		if existing, ok := tgtBySource[st.ID.String()]; ok {
			effName := st.Name
			if !strings.EqualFold(effName, existing.Name) {
				collision := false
				for _, t := range tgtTiers {
					if t.ID == existing.ID {
						continue
					}
					if strings.EqualFold(t.Name, effName) {
						collision = true
						break
					}
				}
				if collision {
					effName = existing.Name
					slog.Warn("sync tiers: rename collision, keeping old name", "name", st.Name)
				}
			}
			needs := existing.Name != effName || existing.Idx != st.Idx ||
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
				syncTierMembers(ctx, qtx, tx, st.ID, existing.ID, targetWS)
				syncTierRoleRowsForTier(ctx, qtx, tx, st.ID, existing.ID, targetWS)
				continue
			}
			_, _ = tx.Exec(ctx, `
				UPDATE model_tier
				SET name = $1, idx = $2, runtime_id = $3, provider = $4, model = $5,
				    thinking_level = $6, service_tier = $7, cost = $8, quality = $9,
				    provider_slots = $10, enabled = $11, roles = $12, manual_only = $13,
				    quota_kind = $14, is_free = $15, auto_pick = $16, quota_kinds = $17,
				    ctx_max_tokens = $18, compact_at_pct = $19, custom_args = $20,
				    allow_fallback = $21, context_ceiling_tokens = $22, cost_model = $23,
				    cost_config = $24, first_output_timeout_sec = $25, updated_at = now()
				WHERE id = $26
			`, effName, st.Idx, runtimeID, st.Provider, st.Model, st.ThinkingLevel,
				st.ServiceTier, st.Cost, st.Quality, st.ProviderSlots, st.Enabled,
				st.Roles, st.ManualOnly, st.QuotaKind, st.IsFree, st.AutoPick,
				st.QuotaKinds, st.CtxMaxTokens, st.CompactAtPct, st.CustomArgs,
				st.AllowFallback, st.ContextCeilingTokens, st.CostModel, st.CostConfig,
				st.FirstOutputTimeoutSec, existing.ID)
			syncTierMembers(ctx, qtx, tx, st.ID, existing.ID, targetWS)
			syncTierRoleRowsForTier(ctx, qtx, tx, st.ID, existing.ID, targetWS)
			continue
		}
		if existing, ok := tgtByName[strings.ToLower(st.Name)]; ok {
			if !opts.AdoptTiers[strings.ToLower(st.Name)] {
				continue
			}
			_, _ = tx.Exec(ctx, `UPDATE model_tier SET source_tier_id = $1, updated_at = now() WHERE id = $2`, st.ID, existing.ID)
			_, _ = tx.Exec(ctx, `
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
			syncTierMembers(ctx, qtx, tx, st.ID, existing.ID, targetWS)
			syncTierRoleRowsForTier(ctx, qtx, tx, st.ID, existing.ID, targetWS)
			continue
		}
		row, err := qtx.CreateModelTier(ctx, db.CreateModelTierParams{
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
			return err
		}
		syncTierMembers(ctx, qtx, tx, st.ID, row.ID, targetWS)
		syncTierRoleRowsForTier(ctx, qtx, tx, st.ID, row.ID, targetWS)
	}
	for _, t := range tgtTiers {
		if !t.SourceTierID.Valid {
			continue
		}
		if srcIDSet[t.SourceTierID.String()] {
			continue
		}
		_, _ = tx.Exec(ctx, `UPDATE model_tier SET enabled = FALSE, updated_at = now() WHERE id = $1`, t.ID)
	}
	return nil
}

// syncWorkspaceConfig performs a full idempotent sync from sourceWS to targetWS.
func syncWorkspaceConfig(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	return syncWorkspaceConfigWithOptions(ctx, h, sourceWS, targetWS, syncOptionsFromContext(ctx))
}

func syncWorkspaceConfigWithOptions(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID, opts syncOptions) error {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return nil
	}
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := h.Queries.WithTx(tx)
	if err := syncTierRoleRegistry(ctx, qtx, tx, sourceWS, targetWS, opts); err != nil {
		return err
	}
	if err := syncModelTiers(ctx, qtx, tx, sourceWS, targetWS, opts); err != nil {
		return err
	}
	if err := syncWorkspaceConfigAssets(ctx, qtx, tx, sourceWS, targetWS, opts); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CreateWorkspaceConfigLink links target workspace (URL id) to source.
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
		SourceWorkspaceID string   `json:"source_workspace_id"`
		AdoptTiers        []string `json:"adopt_tiers"`
		AdoptRoles        []string `json:"adopt_roles"`
		AdoptAgents       []string `json:"adopt_agents"`
		AdoptSkills       []string `json:"adopt_skills"`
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
	if _, ok := h.requireWorkspaceRole(w, r, srcWS, "source workspace not found", "owner", "admin"); !ok {
		return
	}
	if !callerOwnsRuntime(r, h, wsUUID, caller.UserID) || !callerOwnsRuntime(r, h, srcUUID, caller.UserID) {
		writeError(w, http.StatusForbidden, "runtime ownership required")
		return
	}
	if !workspaceConfigLinkSourceAllowed(r.Context(), h, srcUUID) {
		writeError(w, http.StatusConflict, "source workspace is itself linked (no chains)")
		return
	}
	links, err := h.Queries.GetWorkspaceConfigLinkBySource(r.Context(), wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
		return
	}
	if len(links) > 0 {
		writeError(w, http.StatusConflict, "workspace is already a source for another workspace")
		return
	}

	opts := syncOptions{AdoptTiers: map[string]bool{}, AdoptRoles: map[string]bool{}, AdoptAgents: map[string]bool{}, AdoptSkills: map[string]bool{}}
	for _, n := range in.AdoptTiers {
		opts.AdoptTiers[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, n := range in.AdoptRoles {
		opts.AdoptRoles[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, n := range in.AdoptAgents {
		opts.AdoptAgents[strings.ToLower(strings.TrimSpace(n))] = true
	}
	for _, n := range in.AdoptSkills {
		opts.AdoptSkills[strings.ToLower(strings.TrimSpace(n))] = true
	}

	// same source: just re-sync, do not detach
	if existing, err := h.Queries.GetWorkspaceConfigLink(r.Context(), wsUUID); err == nil && existing.SourceWorkspaceID == srcUUID {
		ctx := withSyncOptions(r.Context(), opts)
		if err := syncWorkspaceConfigTx(ctx, h, srcUUID, wsUUID); err != nil {
			writeError(w, http.StatusInternalServerError, "sync failed")
			return
		}
		writeJSON(w, http.StatusOK, existing)
		return
	}

	// Re-link in one transaction: detach, upsert link, sync.
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
		return
	}
	defer tx.Rollback(r.Context())
	qtx := h.Queries.WithTx(tx)

	if existing, err := qtx.GetWorkspaceConfigLink(r.Context(), wsUUID); err == nil {
		detachCopies(r.Context(), h, tx, existing.SourceWorkspaceID, wsUUID)
		if _, err := qtx.DeleteWorkspaceConfigLink(r.Context(), wsUUID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to link")
			return
		}
	}
	row, err := qtx.CreateWorkspaceConfigLink(r.Context(), db.CreateWorkspaceConfigLinkParams{
		WorkspaceID:       wsUUID,
		SourceWorkspaceID: srcUUID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
		return
	}
	if err := syncTierRoleRegistry(r.Context(), qtx, tx, srcUUID, wsUUID, opts); err != nil {
		_, _ = qtx.DeleteWorkspaceConfigLink(r.Context(), wsUUID)
		writeError(w, http.StatusInternalServerError, "sync failed")
		return
	}
	if err := syncModelTiers(r.Context(), qtx, tx, srcUUID, wsUUID, opts); err != nil {
		_, _ = qtx.DeleteWorkspaceConfigLink(r.Context(), wsUUID)
		writeError(w, http.StatusInternalServerError, "sync failed")
		return
	}
	if err := syncWorkspaceConfigAssets(r.Context(), qtx, tx, srcUUID, wsUUID, opts); err != nil {
		_, _ = qtx.DeleteWorkspaceConfigLink(r.Context(), wsUUID)
		writeError(w, http.StatusInternalServerError, "sync failed")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to link")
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
		detachCopies(r.Context(), h, nil, existing.SourceWorkspaceID, wsUUID)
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

// PreviewWorkspaceConfigLink returns what a link would create/adopt/skip.
func (h *Handler) PreviewWorkspaceConfigLink(w http.ResponseWriter, r *http.Request) {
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
	srcWS := strings.TrimSpace(r.URL.Query().Get("source"))
	srcUUID, ok := parseUUIDOrBadRequest(w, srcWS, "source workspace id")
	if !ok {
		return
	}
	if _, ok := h.requireWorkspaceRole(w, r, srcWS, "source workspace not found", "owner", "admin"); !ok {
		return
	}
	if !callerOwnsRuntime(r, h, wsUUID, caller.UserID) || !callerOwnsRuntime(r, h, srcUUID, caller.UserID) {
		writeError(w, http.StatusForbidden, "runtime ownership required")
		return
	}
	preview, err := previewWorkspaceConfig(r.Context(), h, srcUUID, wsUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "preview failed")
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

type workspaceConfigPreviewRole struct {
	Key       string `json:"key"`
	Action    string `json:"action"`
	Adoptable bool   `json:"adoptable"`
}

type workspaceConfigPreviewTier struct {
	Name         string `json:"name"`
	Action       string `json:"action"`
	Adoptable    bool   `json:"adoptable"`
	RuntimeBound bool   `json:"runtime_bound"`
}

type workspaceConfigPreviewSkill struct {
	Name      string `json:"name"`
	Action    string `json:"action"`
	Adoptable bool   `json:"adoptable"`
}

type workspaceConfigPreviewAgent struct {
	Name         string `json:"name"`
	Action       string `json:"action"`
	Adoptable    bool   `json:"adoptable"`
	RuntimeBound bool   `json:"runtime_bound"`
	NeedsSetup   bool   `json:"needs_setup"`
}

type workspaceConfigPreview struct {
	Roles  []workspaceConfigPreviewRole  `json:"roles"`
	Tiers  []workspaceConfigPreviewTier  `json:"tiers"`
	Skills []workspaceConfigPreviewSkill `json:"skills"`
	Agents []workspaceConfigPreviewAgent `json:"agents"`
}

func previewWorkspaceConfig(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) (workspaceConfigPreview, error) {
	out := workspaceConfigPreview{Roles: []workspaceConfigPreviewRole{}, Tiers: []workspaceConfigPreviewTier{}, Skills: []workspaceConfigPreviewSkill{}, Agents: []workspaceConfigPreviewAgent{}}
	srcRoles, err := h.Queries.ListTierRolesByWorkspace(ctx, sourceWS)
	if err != nil {
		return out, err
	}
	tgtRoles, err := h.Queries.ListTierRolesByWorkspace(ctx, targetWS)
	if err != nil {
		return out, err
	}
	tgtRoleBySource := map[string]db.TierRole{}
	tgtRoleByName := map[string]db.TierRole{}
	for _, r := range tgtRoles {
		if r.SourceRoleID.Valid {
			tgtRoleBySource[r.SourceRoleID.String()] = r
		}
		tgtRoleByName[strings.ToLower(r.Key)] = r
	}
	for _, sr := range srcRoles {
		if _, ok := tgtRoleBySource[sr.ID.String()]; ok {
			out.Roles = append(out.Roles, workspaceConfigPreviewRole{Key: sr.Key, Action: "update", Adoptable: false})
			continue
		}
		if _, ok := tgtRoleByName[strings.ToLower(sr.Key)]; ok {
			out.Roles = append(out.Roles, workspaceConfigPreviewRole{Key: sr.Key, Action: "skip", Adoptable: true})
			continue
		}
		out.Roles = append(out.Roles, workspaceConfigPreviewRole{Key: sr.Key, Action: "create", Adoptable: false})
	}

	srcTiers, err := h.Queries.ListModelTiers(ctx, sourceWS)
	if err != nil {
		return out, err
	}
	tgtTiers, err := h.Queries.ListModelTiers(ctx, targetWS)
	if err != nil {
		return out, err
	}
	tgtTierBySource := map[string]db.ModelTier{}
	tgtTierByName := map[string]db.ModelTier{}
	for _, t := range tgtTiers {
		if t.SourceTierID.Valid {
			tgtTierBySource[t.SourceTierID.String()] = t
		}
		tgtTierByName[strings.ToLower(t.Name)] = t
	}
	for _, st := range srcTiers {
		runtimeBound := true
		if st.RuntimeID.Valid {
			if rt := translateAgentRuntime(ctx, h.Queries, st.RuntimeID, targetWS); !rt.Valid {
				runtimeBound = false
			}
		}
		if _, ok := tgtTierBySource[st.ID.String()]; ok {
			out.Tiers = append(out.Tiers, workspaceConfigPreviewTier{Name: st.Name, Action: "update", Adoptable: false, RuntimeBound: runtimeBound})
			continue
		}
		if _, ok := tgtTierByName[strings.ToLower(st.Name)]; ok {
			out.Tiers = append(out.Tiers, workspaceConfigPreviewTier{Name: st.Name, Action: "skip", Adoptable: true, RuntimeBound: runtimeBound})
			continue
		}
		out.Tiers = append(out.Tiers, workspaceConfigPreviewTier{Name: st.Name, Action: "create", Adoptable: false, RuntimeBound: runtimeBound})
	}
	skills, agents, err := previewWorkspaceConfigAssets(ctx, h, sourceWS, targetWS)
	if err != nil {
		return out, err
	}
	out.Skills = skills
	out.Agents = agents
	return out, nil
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

// syncWorkspaceConfigTx wraps sync in error return.
func syncWorkspaceConfigTx(ctx context.Context, h *Handler, sourceWS, targetWS pgtype.UUID) error {
	return syncWorkspaceConfig(ctx, h, sourceWS, targetWS)
}

// syncWorkspaceConfigOnDaemonRegister is the one-line hook called from
// DaemonRegister for S3 config sync on registration.
func syncWorkspaceConfigOnDaemonRegister(ctx context.Context, h *Handler, ws pgtype.UUID) {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return
	}
	if link, err := h.Queries.GetWorkspaceConfigLink(ctx, ws); err == nil {
		if err := syncWorkspaceConfig(ctx, h, link.SourceWorkspaceID, ws); err != nil {
			slog.Warn("sync on registration failed", "error", err, "target", ws)
		}
	}
	for _, target := range linkedWorkspacesForSource(ctx, h, ws) {
		if err := syncWorkspaceConfig(ctx, h, ws, target); err != nil {
			slog.Warn("sync on registration failed", "error", err, "source", ws, "target", target)
		}
	}
}

// StartWorkspaceConfigRepairLoop runs periodic repair of linked workspace configs.
func StartWorkspaceConfigRepairLoop(ctx context.Context, h *Handler) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RepairWorkspaceConfigLinks(ctx, h)
		}
	}
}

// RepairWorkspaceConfigLinks re-syncs every linked workspace (periodic repair).
func RepairWorkspaceConfigLinks(ctx context.Context, h *Handler) {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return
	}
	r, err := h.DB.Query(ctx, `SELECT workspace_id, source_workspace_id FROM workspace_config_link`)
	if err != nil {
		slog.Warn("repair: list links failed", "error", err)
		return
	}
	defer r.Close()
	for r.Next() {
		var ws, src pgtype.UUID
		if err := r.Scan(&ws, &src); err != nil {
			slog.Warn("repair: scan failed", "error", err)
			continue
		}
		if err := syncWorkspaceConfig(ctx, h, src, ws); err != nil {
			slog.Warn("repair: sync failed", "error", err, "target", ws)
		}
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

func detachCopies(ctx context.Context, h *Handler, tx pgx.Tx, sourceWS, targetWS pgtype.UUID) {
	exec := func(sql string, args ...any) {
		if tx != nil {
			_, _ = tx.Exec(ctx, sql, args...)
		} else {
			_, _ = h.DB.Exec(ctx, sql, args...)
		}
	}
	exec(`UPDATE model_tier SET source_tier_id = NULL, updated_at = now() WHERE workspace_id = $1 AND source_tier_id IS NOT NULL`, targetWS)
	exec(`UPDATE tier_role SET source_role_id = NULL WHERE workspace_id = $1 AND source_role_id IS NOT NULL`, targetWS)
	exec(`DELETE FROM workspace_config_copy WHERE workspace_id = $1`, targetWS)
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
