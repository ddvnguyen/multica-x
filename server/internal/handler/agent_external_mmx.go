package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/logger"
	obsmetrics "github.com/multica-ai/multica/server/internal/metrics"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// externalForbiddenFields are runtime/model/tier/role/secret-config fields
// that an external cloud identity agent must never accept on create or update
// (M-1384 / M-1378 S2).
var externalForbiddenFields = []string{
	"runtime_id", "runtime_config", "runtime_mode",
	"model", "thinking_level", "service_tier",
	"use_tiers", "tier_ids", "role",
	"tier_role", "implements_role_id",
	"account_mode", "account_id",
	"custom_env", "custom_args", "mcp_config",
	"composio_toolkit_allowlist", "skill_ids",
}

// validateExternalAgentUpdate rejects subtype changes and any runtime, model,
// tier, role, or secret-config field updates on an existing external agent.
func validateExternalAgentUpdate(w http.ResponseWriter, req UpdateAgentRequest, rawFields map[string]json.RawMessage) bool {
	if hasField(rawFields, "subtype") {
		if req.Subtype == nil || *req.Subtype != "external" {
			writeError(w, http.StatusBadRequest, "external agent subtype cannot be changed")
			return false
		}
	}
	if field := firstPresentField(rawFields, externalForbiddenFields); field != "" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is not valid on an external agent", field))
		return false
	}
	return true
}

// createExternalAgent creates a runtime-less cloud identity agent
// (subtype = "external", runtime_mode = "cloud", runtime_id = NULL) that can
// hold mag_ API tokens for author attribution without local task dispatch.
func (h *Handler) createExternalAgent(
	w http.ResponseWriter,
	r *http.Request,
	req CreateAgentRequest,
	rawFields map[string]json.RawMessage,
	wsUUID pgtype.UUID,
	workspaceID, ownerID string,
	conversationStarters []AgentConversationStarter,
) {
	if !h.requireRoleManager(w, r, workspaceID) {
		return
	}
	if field := firstPresentField(rawFields, externalForbiddenFields); field != "" {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s is not valid on an external agent", field))
		return
	}

	_, hasTargets := rawFields["invocation_targets"]
	legacyVis := req.Visibility
	perm, _, permErr := parsePermissionInput(wsUUID, req.PermissionMode, req.InvocationTargets, req.PermissionMode != nil, hasTargets, &legacyVis)
	if permErr != nil {
		writeError(w, http.StatusBadRequest, permErr.Error())
		return
	}

	existingAvatars, _ := h.Queries.ListActiveAgentAvatars(r.Context(), wsUUID)
	avatarURL, ok := h.newAgentAvatar(w, r, req.AvatarURL, existingAvatars)
	if !ok {
		return
	}
	sp, _ := json.Marshal(conversationStarters)

	isFirstAgent := false
	if existing, listErr := h.Queries.ListAgents(r.Context(), wsUUID); listErr == nil {
		isFirstAgent = len(existing) == 0
	}

	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to start external agent create transaction")
		return
	}
	qtx := h.Queries.WithTx(tx)
	params, err := h.sealEmptyAgentSecrets(wsUUID, db.CreateAgentParams{
		WorkspaceID:          wsUUID,
		Name:                 req.Name,
		Description:          req.Description,
		Instructions:         req.Instructions,
		AvatarUrl:            avatarURL,
		RuntimeMode:          "cloud",
		RuntimeConfig:        []byte("{}"),
		RuntimeID:            pgtype.UUID{},
		Visibility:           perm.legacyVisibility(),
		PermissionMode:       perm.mode,
		MaxConcurrentTasks:   req.MaxConcurrentTasks,
		OwnerID:              parseUUID(ownerID),
		ConversationStarters: sp,
		AccountMode:          "default",
		Subtype:              "external",
	})
	if err != nil {
		_ = tx.Rollback(r.Context())
		writeError(w, http.StatusInternalServerError, "failed to seal external agent settings")
		return
	}
	created, err := qtx.CreateAgent(r.Context(), params)
	if err != nil {
		_ = tx.Rollback(r.Context())
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "agent_workspace_name_unique" {
			writeError(w, http.StatusConflict, fmt.Sprintf("an agent named %q already exists in this workspace", req.Name))
			return
		}
		slog.Warn("create external agent failed", append(logger.RequestAttrs(r), "error", err, "workspace_id", workspaceID)...)
		writeError(w, http.StatusInternalServerError, "failed to create external agent")
		return
	}
	if err := replaceInvocationTargetsWithQueries(r.Context(), qtx, created.ID, parseUUID(ownerID), perm.targets); err != nil {
		_ = tx.Rollback(r.Context())
		writeError(w, http.StatusInternalServerError, "failed to save external agent access")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to commit external agent create")
		return
	}
	slog.Info("external agent created", append(logger.RequestAttrs(r), "agent_id", uuidToString(created.ID), "name", created.Name, "workspace_id", workspaceID)...)

	resp := h.agentToResponse(created)
	if err := h.enrichAgentResponseWithTargets(r.Context(), &resp, created.ID); err != nil {
		slog.Warn("create external agent: load invocation targets for response failed", append(logger.RequestAttrs(r), "error", err)...)
	}
	actorType, actorID := h.resolveActor(r, ownerID, workspaceID)
	h.publish(protocol.EventAgentCreated, workspaceID, actorType, actorID, map[string]any{"agent": broadcastAgentResponse(resp)})
	obsmetrics.RecordEvent(h.Analytics, h.Metrics, analytics.AgentCreated(ownerID, workspaceID, uuidToString(created.ID), "", "", req.Template, isFirstAgent))
	redactAgentResponseForActor(&resp, r, actorType)
	writeJSON(w, http.StatusCreated, resp)
}
