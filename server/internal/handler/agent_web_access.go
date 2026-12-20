package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-940 S2: temporary *.ddvnguyen.com web access per run via Cloudflare Access
// service tokens. One token per grant, deleted at run end, 1h expiry backstop.

const (
	agentAccessGrantAuditOutcomeMinted  = "minted"
	agentAccessGrantAuditOutcomeRefused  = "refused"
	agentAccessGrantAuditOutcomeFailed   = "failed"
	agentAccessGrantAuditOutcomeRevoked  = "revoked"

	maxAgentAccessGrantRequestBytes = 64 << 10
	agentAccessGrantCap             = 10
)

type agentAccessGrantRequest struct {
	Host string `json:"host"`
}

type agentAccessGrant struct {
	Host         string `json:"host"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	ExpiresAt    string `json:"expires_at"`
	GrantID      string `json:"grant_id,omitempty"`
}

type agentAccessRevokeRequest struct {
	GrantID  string `json:"grant_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
}

func webAccessAllowlist() []string {
	raw := strings.TrimSpace(os.Getenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST"))
	if raw == "" {
		raw = "dsh-z,basalt"
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.ToLower(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isHostAllowed(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return false
	}
	// Allow both short names and full hostnames.
	allowed := webAccessAllowlist()
	for _, a := range allowed {
		if host == a || host == a+".ddvnguyen.com" {
			return true
		}
	}
	// Also allow if the host's first label is allowlisted.
	label := host
	if i := strings.IndexByte(label, '.'); i >= 0 {
		label = label[:i]
	}
	for _, a := range allowed {
		if label == a {
			return true
		}
	}
	return false
}

func normalizeHost(host string) string {
	host = strings.TrimSpace(strings.ToLower(host))
	host = strings.TrimPrefix(host, "https://")
	host = strings.TrimPrefix(host, "http://")
	host = strings.TrimSuffix(host, "/")
	return host
}

func (h *Handler) IssueAgentAccessGrant(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access requires an agent task token")
		return
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access requires an agent task token")
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeErrorCode(w, http.StatusForbidden, "workspace_mismatch", "task token is not bound to a workspace")
		return
	}
	workspaceUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace id")
		return
	}

	var req agentAccessGrantRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, maxAgentAccessGrantRequestBytes)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	host := normalizeHost(req.Host)
	if host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}
	if !isHostAllowed(host) {
		auditAccessGrant(ctx(r), h, workspaceUUID, task, "", "", "refused", "host_not_allowlisted")
		writeErrorCode(w, http.StatusForbidden, "host_not_allowlisted", "host is not in the web access allowlist")
		return
	}

	// Concurrency cap.
	var active int
	if err := h.DB.QueryRow(r.Context(), `SELECT count(*) FROM agent_access_grant WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`).Scan(&active); err == nil {
		if active >= agentAccessGrantCap {
			auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "refused", "concurrency_cap_reached")
			writeErrorCode(w, http.StatusTooManyRequests, "concurrency_cap_reached", "too many concurrent web access grants")
			return
		}
	}

	if h.CloudflareAccess == nil || !h.CloudflareAccess.Enabled() {
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "cloudflare_not_configured")
		writeErrorCode(w, http.StatusServiceUnavailable, "cloudflare_not_configured", "agent web access is not configured on this server")
		return
	}

	var userID pgtype.UUID
	if run, ok := h.taskRun(r); ok {
		userID = run.RuntimeOwnerID
	}

	tokenName := "mmx-" + host + "-" + task.ID.String()[:8]
	tok, err := h.CloudflareAccess.CreateServiceToken(r.Context(), tokenName, "1h")
	if err != nil {
		slog.WarnContext(r.Context(), "agent web access: create service token failed", "host", host, "error", err)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "cloudflare_create_failed")
		writeErrorCode(w, http.StatusBadGateway, "cloudflare_create_failed", "failed to create the web access service token")
		return
	}

	// Record active grant.
	var grantID string
	err = h.DB.QueryRow(r.Context(), `INSERT INTO agent_access_grant (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		workspaceUUID, task.ID, task.AgentID, userID, host, tok.ID, tok.ClientID, tok.ExpiresAt).Scan(&grantID)
	if err != nil {
		slog.ErrorContext(r.Context(), "agent web access: grant insert failed", "error", err)
		// best-effort delete token
		_ = h.CloudflareAccess.DeleteServiceToken(r.Context(), tok.ID)
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}

	auditAccessGrantWithClient(r.Context(), h, workspaceUUID, task, host, tok.ID, tok.ClientID, "minted", "")

	writeJSON(w, http.StatusOK, agentAccessGrant{
		Host:         host,
		ClientID:     tok.ClientID,
		ClientSecret: tok.Secret,
		ExpiresAt:    tok.ExpiresAt.UTC().Format(time.RFC3339),
		GrantID:      grantID,
	})
}

func (h *Handler) RevokeAgentAccessGrant(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access requires an agent task token")
		return
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access requires an agent task token")
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeErrorCode(w, http.StatusForbidden, "workspace_mismatch", "task token is not bound to a workspace")
		return
	}
	workspaceUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid workspace id")
		return
	}

	var req agentAccessRevokeRequest
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, maxAgentAccessGrantRequestBytes)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}

	// Find grant.
	var grantID, cfTokenID, host, clientID string
	var err2 error
	if req.GrantID != "" {
		err2 = h.DB.QueryRow(r.Context(), `SELECT id, cf_service_token_id, host, client_id FROM agent_access_grant WHERE id=$1 AND task_id=$2`, req.GrantID, task.ID).Scan(&grantID, &cfTokenID, &host, &clientID)
	} else if req.ClientID != "" {
		err2 = h.DB.QueryRow(r.Context(), `SELECT id, cf_service_token_id, host, client_id FROM agent_access_grant WHERE client_id=$1 AND task_id=$2`, req.ClientID, task.ID).Scan(&grantID, &cfTokenID, &host, &clientID)
	} else {
		writeError(w, http.StatusBadRequest, "grant_id or client_id is required")
		return
	}
	if err2 != nil {
		writeErrorCode(w, http.StatusNotFound, "grant_not_found", "web access grant not found")
		return
	}

	if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && cfTokenID != "" {
		if err := h.CloudflareAccess.DeleteServiceToken(r.Context(), cfTokenID); err != nil {
			slog.WarnContext(r.Context(), "agent web access: delete service token failed", "error", err)
		}
	}
	_, _ = h.DB.Exec(r.Context(), `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1`, grantID)
	auditAccessGrantWithClient(r.Context(), h, workspaceUUID, task, host, cfTokenID, clientID, "revoked", "")
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "grant_id": grantID})
}

func auditAccessGrant(ctx context.Context, h *Handler, workspaceID pgtype.UUID, task db.AgentTaskQueue, host, clientID, outcome, reason string) {
	auditAccessGrantWithClient(ctx, h, workspaceID, task, host, "", clientID, outcome, reason)
}

func auditAccessGrantWithClient(ctx context.Context, h *Handler, workspaceID pgtype.UUID, task db.AgentTaskQueue, host, cfTokenID, clientID, outcome, reason string) {
	_, err := h.DB.Exec(ctx, `INSERT INTO agent_access_grant_audit (workspace_id, task_id, agent_id, host, cf_service_token_id, client_id, outcome, reason) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		workspaceID, task.ID, task.AgentID, host, cfTokenID, clientID, outcome, reason)
	if err != nil {
		slog.WarnContext(ctx, "agent web access: audit insert failed", "error", err)
	}
}

func ctx(r *http.Request) context.Context { return r.Context() }

