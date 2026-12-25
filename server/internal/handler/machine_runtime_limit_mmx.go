package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentconfig"
	"github.com/multica-ai/multica/server/internal/featureflags"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type machineRuntimeLimitResponse struct {
	RuntimeKey    string `json:"runtime_key"`
	DaemonID      string `json:"daemon_id"`
	MaxConcurrent *int32 `json:"max_concurrent"`
	Shared        bool   `json:"shared"`
	Workspaces    int64  `json:"workspaces"`
	Supported     bool   `json:"supported"`
}

func (h *Handler) machineRuntimeLimitViewMMX(ctx context.Context, rt db.AgentRuntime) (machineRuntimeLimitResponse, error) {
	target, err := h.Queries.GetMMXMachineRuntimeTarget(ctx, rt.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return machineRuntimeLimitResponse{}, nil
		}
		return machineRuntimeLimitResponse{}, err
	}
	resp := machineRuntimeLimitResponse{
		RuntimeKey: target.RuntimeKey,
		DaemonID:   target.DaemonID.String,
	}
	if !target.OwnerID.Valid || !target.DaemonID.Valid || target.RuntimeKey == "" {
		return resp, nil
	}
	resp.Supported = true
	limit, err := h.Queries.GetMMXMachineRuntimeLimit(ctx, db.GetMMXMachineRuntimeLimitParams{
		OwnerID:    uuidToString(target.OwnerID),
		DaemonID:   target.DaemonID.String,
		RuntimeKey: target.RuntimeKey,
	})
	if err == nil {
		value := limit
		resp.MaxConcurrent = &value
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return machineRuntimeLimitResponse{}, err
	}
	workspaces, err := h.Queries.CountMMXMachineRuntimeWorkspaces(ctx, db.CountMMXMachineRuntimeWorkspacesParams{
		OwnerID:    target.OwnerID,
		DaemonID:   target.DaemonID,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		return machineRuntimeLimitResponse{}, err
	}
	resp.Workspaces = workspaces
	resp.Shared = workspaces > 1
	return resp, nil
}

// GetMachineRuntimeLimitMMX returns the machine-wide concurrency limit that
// applies to this runtime's owner + machine + runtime key across workspaces.
func (h *Handler) GetMachineRuntimeLimitMMX(w http.ResponseWriter, r *http.Request) {
	if !featureflags.MmxSharedConfigEnabled(r.Context(), h.FeatureFlags) {
		writeError(w, http.StatusNotFound, "machine runtime limit is not available")
		return
	}
	runtimeID := chi.URLParam(r, "runtimeId")
	rt, _, ok := h.requireRuntimeReadAccess(w, r, obsmetrics.RuntimeLookupSourceRuntimeAPI, runtimeID)
	if !ok {
		return
	}
	resp, err := h.machineRuntimeLimitViewMMX(r.Context(), rt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get machine runtime limit")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type updateMachineRuntimeLimitRequest struct {
	MaxConcurrent json.RawMessage `json:"max_concurrent"`
}

func parseMachineRuntimeLimitMMX(raw json.RawMessage) (pgtype.Int4, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return pgtype.Int4{}, errors.New("max_concurrent is required (integer or null)")
	}
	if trimmed == "null" {
		return pgtype.Int4{}, nil
	}
	var v int32
	if err := json.Unmarshal(raw, &v); err != nil {
		return pgtype.Int4{}, errors.New("max_concurrent must be an integer or null")
	}
	if err := agentconfig.ValidateMaxConcurrentTasks(v); err != nil {
		return pgtype.Int4{}, fmt.Errorf("max_concurrent %w", err)
	}
	return pgtype.Int4{Int32: v, Valid: true}, nil
}

// UpdateMachineRuntimeLimitMMX sets or clears the machine-wide concurrency
// limit for this runtime's owner + machine + runtime key. All enabled runtime
// instances sharing that identity are woken so queued work can claim the
// newly opened slots.
func (h *Handler) UpdateMachineRuntimeLimitMMX(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		writeError(w, http.StatusNotFound, "machine runtime limit is not available")
		return
	}
	runtimeID := chi.URLParam(r, "runtimeId")
	rt, member, ok := h.loadRuntimeForRequest(w, r, obsmetrics.RuntimeLookupSourceRuntimeAPI, runtimeID)
	if !ok {
		return
	}
	if !h.canSetRuntimeVisibility(r, member, rt) {
		writeError(w, http.StatusForbidden, "only the runtime owner can change the machine limit")
		return
	}
	var req updateMachineRuntimeLimitRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	limit, err := parseMachineRuntimeLimitMMX(req.MaxConcurrent)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	target, err := h.Queries.GetMMXMachineRuntimeTarget(ctx, rt.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to resolve machine runtime")
		return
	}
	if !target.OwnerID.Valid || !target.DaemonID.Valid || target.RuntimeKey == "" {
		writeError(w, http.StatusBadRequest, "machine limit requires a machine-bound runtime with an owner")
		return
	}
	ownerID := uuidToString(target.OwnerID)
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to begin transaction")
		return
	}
	defer tx.Rollback(ctx)
	qtx := h.Queries.WithTx(tx)
	if err := qtx.LockMMXMachineRuntimeKey(ctx, db.LockMMXMachineRuntimeKeyParams{
		OwnerID:    ownerID,
		DaemonID:   target.DaemonID.String,
		RuntimeKey: target.RuntimeKey,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to lock machine runtime limit")
		return
	}
	if limit.Valid {
		if err := qtx.UpsertMMXMachineRuntimeLimit(ctx, db.UpsertMMXMachineRuntimeLimitParams{
			OwnerID:       ownerID,
			DaemonID:      target.DaemonID.String,
			RuntimeKey:    target.RuntimeKey,
			MaxConcurrent: limit.Int32,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to save machine runtime limit")
			return
		}
	} else {
		if err := qtx.DeleteMMXMachineRuntimeLimit(ctx, db.DeleteMMXMachineRuntimeLimitParams{
			OwnerID:    ownerID,
			DaemonID:   target.DaemonID.String,
			RuntimeKey: target.RuntimeKey,
		}); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to clear machine runtime limit")
			return
		}
	}
	runtimeIDs, err := qtx.ListMMXMachineRuntimeIDs(ctx, db.ListMMXMachineRuntimeIDsParams{
		OwnerID:    target.OwnerID,
		DaemonID:   target.DaemonID,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list machine runtimes")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit machine runtime limit")
		return
	}
	if h.TaskService != nil {
		for _, id := range runtimeIDs {
			h.TaskService.NotifyRuntimeCapacityChanged(id)
		}
	}
	resp, err := h.machineRuntimeLimitViewMMX(ctx, rt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read machine runtime limit")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// clearMachineCooldownRowsMMX clears the machine-wide cooldown rows that the
// resolver overlay would otherwise re-apply after an explicit "clear cooldown".
// The runtime owner clears every row (tier and member) on the same machine
// runtime key + model; any other workspace admin clears only rows inside the
// tier's workspace. Returns false when the shared-config overlay does not apply,
// so the caller can fall back to the tier-scoped clear.
func (h *Handler) clearMachineCooldownRowsMMX(ctx context.Context, r *http.Request, wsUUID pgtype.UUID, tier db.ModelTier, member db.Member) (bool, error) {
	if !featureflags.MmxSharedConfigEnabled(ctx, h.FeatureFlags) {
		return false, nil
	}
	runtimeID := tier.RuntimeID
	if !runtimeID.Valid {
		members, err := h.Queries.ListModelTierMembers(ctx, tier.ID)
		if err != nil {
			return false, err
		}
		for _, m := range members {
			if m.RuntimeID.Valid {
				runtimeID = m.RuntimeID
				break
			}
		}
	}
	if !runtimeID.Valid || tier.Model == "" {
		return false, nil
	}
	target, err := h.Queries.GetMMXMachineRuntimeTarget(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if !target.OwnerID.Valid || !target.DaemonID.Valid || target.RuntimeKey == "" {
		return false, nil
	}
	allWorkspaces := target.OwnerID == member.UserID && h.requestIsUser(r, target.OwnerID)
	memberParams := db.ClearMMXMachineMemberCooldownsParams{
		RuntimeID:     runtimeID,
		Model:         tier.Model,
		AllWorkspaces: allWorkspaces,
		WorkspaceID:   wsUUID,
	}
	if err := h.Queries.ClearMMXMachineMemberCooldowns(ctx, memberParams); err != nil {
		return false, err
	}
	tierParams := db.ClearMMXMachineTierCooldownsParams{
		RuntimeID:     runtimeID,
		Model:         tier.Model,
		AllWorkspaces: allWorkspaces,
		WorkspaceID:   wsUUID,
	}
	if err := h.Queries.ClearMMXMachineTierCooldowns(ctx, tierParams); err != nil {
		return false, err
	}
	return true, nil
}
