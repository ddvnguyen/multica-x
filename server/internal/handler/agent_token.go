package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Agent API tokens (M-983). A `mag_` credential lets a human-approved agent
// call the API as a workspace-bound machine credential of its own: the
// issuing member is recorded on the row, the token is scoped to that
// workspace, and the minting itself is human-only (an `mat_` task token may
// not mint one — same escalation concern as /api/cli-token, MUL-8154).
//
// The full token is shown exactly once, at creation; only the SHA-256 hash
// and a 12-character display prefix are stored. Revocation is immediate and
// irreversible.
const (
	// AgentTokenMaxLifetimeDays is the maximum expiry a caller may request.
	// A token is always minted with a finite lifetime (see below): no
	// non-expiring agent tokens.
	AgentTokenMaxLifetimeDays = 90

	// agentTokenMinLifetimeDays is the smallest lifetime a caller may
	// request. A zero/absent expiry means the default below.
	agentTokenMinLifetimeDays = 1
)

// AgentTokenResponse is the safe view of an agent token row. It never
// carries the token hash.
type AgentTokenResponse struct {
	ID          string  `json:"id"`
	AgentID     string  `json:"agent_id"`
	Name        string  `json:"name"`
	TokenPrefix string  `json:"token_prefix"`
	ExpiresAt   *string `json:"expires_at"`
	LastUsedAt  *string `json:"last_used_at"`
	CreatedAt   string  `json:"created_at"`
	Revoked     bool    `json:"revoked"`
	// AdminScope marks a token explicitly minted for MMX config admin
	// (M-1145): the guarded config routes admit it with an audit entry.
	AdminScope bool `json:"admin_scope"`
	// ActForCreator lets a mag_ request carrying X-MMX-Owner-Request: 1 act
	// for the token's creator (the workspace owner) for invocation/attribution.
	ActForCreator bool    `json:"act_for_creator"`
	IssuerName    *string `json:"issuer_name,omitempty"`
	IssuerEmail   *string `json:"issuer_email,omitempty"`
}

// CreateAgentTokenResponse carries the plaintext token exactly once.
type CreateAgentTokenResponse struct {
	AgentTokenResponse
	Token string `json:"token"`
}

// CreateAgentTokenRequest is the create body. AgentID comes from the URL;
// the token always belongs to that agent.
//
// Scope is empty for a normal worker token, or "admin" for an admin-scoped
// token (M-1145) that may call the workspace config routes guarded by
// AllowTrustedHumanTriggeredAgent / requireTrustedAgentWrite. Admin scope is
// minted only by a workspace owner; every guarded action is audited.
type CreateAgentTokenRequest struct {
	Name          string `json:"name"`
	ExpiresInDays *int   `json:"expires_in_days"`
	Scope         string `json:"scope"`
	ActForCreator bool   `json:"act_for_creator"`
}

// CreateAgentToken mints an agent API token bound to the agent in the URL.
//
// The issuer is the authenticated member (Auth sets X-User-ID). Human-only:
// an agent credential acting for its owner may not mint another durable
// machine credential (RequireHumanActor on the route is the gate; the
// isMachineCredentialActor backstop here mirrors CreatePAT's).
func (h *Handler) CreateAgentToken(w http.ResponseWriter, r *http.Request) {
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}

	agentUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "agent id")
	if !ok {
		return
	}
	agent, ok := h.loadAgentForUser(w, r, uuidToString(agentUUID))
	if !ok {
		return
	}
	if !h.canManageAgent(w, r, agent) {
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeError(w, http.StatusBadRequest, "workspace_id or workspace_slug is required")
		return
	}
	wsUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace_id")
		return
	}
	if agent.ArchivedAt.Valid {
		writeError(w, http.StatusConflict, "agent is archived")
		return
	}

	var req CreateAgentTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}

	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope != "" && scope != "admin" {
		writeError(w, http.StatusBadRequest, `scope must be "admin" or omitted`)
		return
	}
	adminScope := scope == "admin"
	if adminScope {
		// Admin scope reaches routes ordinary mag_ tokens cannot; only a
		// workspace owner can grant it, and the row records that choice so
		// the audit log can name the token. canManageAgent above lets a
		// workspace admin mint worker tokens, not this one.
		member, ok := h.workspaceMember(w, r, workspaceID)
		if !ok {
			return
		}
		if member.Role != "owner" {
			writeError(w, http.StatusForbidden, "only the workspace owner can mint an admin-scoped agent token")
			return
		}
	}
	if req.ActForCreator {
		// Only a workspace owner can grant the act-for-creator switch.
		member, ok := h.workspaceMember(w, r, workspaceID)
		if !ok {
			return
		}
		if member.Role != "owner" {
			writeError(w, http.StatusForbidden, "only the workspace owner can mint an act-for-creator agent token")
			return
		}
	}

	// Default lifetime when not requested: 30 days. Never non-expiring.
	days := 30
	if req.ExpiresInDays != nil {
		days = *req.ExpiresInDays
	}
	if days < agentTokenMinLifetimeDays {
		writeError(w, http.StatusBadRequest, "expires_in_days must be at least 1")
		return
	}
	if days > AgentTokenMaxLifetimeDays {
		writeError(w, http.StatusBadRequest, "expires_in_days must be at most 90")
		return
	}

	rawToken, err := auth.GenerateAgentToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate token")
		return
	}
	prefix := rawToken
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}

	tok, err := h.Queries.CreateAgentToken(r.Context(), db.CreateAgentTokenParams{
		WorkspaceID: wsUUID,
		AgentID:     agentUUID,
		UserID:      parseUUID(userID),
		Name:        name,
		TokenHash:   auth.HashToken(rawToken),
		TokenPrefix: prefix,
		ExpiresAt: pgtype.Timestamptz{
			Time:  time.Now().Add(time.Duration(days) * 24 * time.Hour),
			Valid: true,
		},
		AdminScope:    adminScope,
		ActForCreator: req.ActForCreator,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create token")
		return
	}

	writeJSON(w, http.StatusCreated, CreateAgentTokenResponse{
		AgentTokenResponse: agentTokenToResponse(tok, h.issuerNames(r.Context(), userID)),
		Token:              rawToken,
	})
}

// ListAgentTokens returns every agent token for the agent in the URL,
// revoked rows included, newest first.
func (h *Handler) ListAgentTokens(w http.ResponseWriter, r *http.Request) {
	agentUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "agent id")
	if !ok {
		return
	}
	agent, ok := h.loadAgentForUser(w, r, uuidToString(agentUUID))
	if !ok {
		return
	}
	if !h.canManageAgent(w, r, agent) {
		return
	}
	tokens, err := h.Queries.ListAgentTokensByAgent(r.Context(), agentUUID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list tokens")
		return
	}
	out := make([]AgentTokenResponse, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, agentTokenToResponse(t, h.issuerNames(r.Context(), uuidToString(t.UserID))))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// RevokeAgentToken revokes one token of the agent in the URL. Immediate and
// irreversible: the row is marked revoked and the hash lookup in the auth
// middleware stops resolving on the very next request.
//
// A token id that does not exist for the agent answers 404: the id alone is
// not enough to revoke it, and a caller that guessed or reused a stale id
// should not see a success it did not earn.
func (h *Handler) RevokeAgentToken(w http.ResponseWriter, r *http.Request) {
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return
	}
	_, ok := requireUserID(w, r)
	if !ok {
		return
	}
	agentUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "id"), "agent id")
	if !ok {
		return
	}
	agent, ok := h.loadAgentForUser(w, r, uuidToString(agentUUID))
	if !ok {
		return
	}
	if !h.canManageAgent(w, r, agent) {
		return
	}
	tokenUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "tokenId"), "token id")
	if !ok {
		return
	}
	// The revoke route takes the agent id, so no workspace id is needed: the
	// agent lookup already bounds the call to the caller's workspace. A token
	// id that is not a token of this agent returns no rows -> 404; a revoked
	// row still returns rows, so revoking twice stays 204.
	if _, err := h.Queries.RevokeAgentToken(r.Context(), db.RevokeAgentTokenParams{
		ID:      tokenUUID,
		AgentID: agentUUID,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "agent token not found")
			return
		}
		if writeQueryCancellation(w, r, err) {
			return
		}
		slog.Error("failed to revoke agent token", "error", err)
		writeError(w, http.StatusInternalServerError, "failed to revoke agent token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func agentTokenToResponse(tok db.AgentToken, issuer issuerInfo) AgentTokenResponse {
	resp := AgentTokenResponse{
		ID:            uuidToString(tok.ID),
		AgentID:       uuidToString(tok.AgentID),
		Name:          tok.Name,
		TokenPrefix:   tok.TokenPrefix,
		ExpiresAt:     timestampToPtr(tok.ExpiresAt),
		LastUsedAt:    timestampToPtr(tok.LastUsedAt),
		CreatedAt:     timestampToString(tok.CreatedAt),
		Revoked:       tok.Revoked,
		AdminScope:    tok.AdminScope,
		ActForCreator: tok.ActForCreator,
	}
	if issuer.name != "" {
		resp.IssuerName = &issuer.name
	}
	if issuer.email != "" {
		resp.IssuerEmail = &issuer.email
	}
	return resp
}

type issuerInfo struct {
	name  string
	email string
}

// issuerNames resolves the human who issued a token, for display. A missing
// or deleted user simply yields no name — the token itself stays valid or
// revoked exactly as recorded.
func (h *Handler) issuerNames(ctx context.Context, userID string) issuerInfo {
	var info issuerInfo
	u, err := util.ParseUUID(userID)
	if err != nil {
		return info
	}
	if user, err := h.Queries.GetUser(ctx, u); err == nil {
		info.name = user.Name
		info.email = user.Email
	}
	return info
}
