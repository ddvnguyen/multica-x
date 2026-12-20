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
	agentAccessGrantAuditOutcomeRefused = "refused"
	agentAccessGrantAuditOutcomeFailed  = "failed"
	agentAccessGrantAuditOutcomeRevoked = "revoked"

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

func webAccessBaseDomain() string {
	return strings.TrimSpace(strings.ToLower(os.Getenv("MULTICA_AGENT_WEB_ACCESS_BASE_DOMAIN")))
}

// normalizeHost strictly parses a bare hostname. It rejects schemes, userinfo,
// ports, paths, queries and fragments so a caller cannot smuggle an allowlisted
// label through a crafted host string.
func normalizeHost(host string) (string, bool) {
	host = strings.TrimSpace(host)
	host = strings.ToLower(host)
	if host == "" {
		return "", false
	}
	// Reject any embedded scheme/userinfo/port/path/query/fragment.
	for _, bad := range []string{"://", "@", ":", "/", "?", "#", " "} {
		if strings.Contains(host, bad) {
			return "", false
		}
	}
	// Strip a trailing dot.
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return "", false
	}
	// Validate characters.
	for _, r := range host {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.') {
			return "", false
		}
	}
	if strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return "", false
	}
	return host, true
}

func isHostAllowed(host string) bool {
	if host == "" {
		return false
	}
	allowed := webAccessAllowlist()
	base := webAccessBaseDomain()
	for _, a := range allowed {
		if host == a {
			return true
		}
		if base != "" && host == a+"."+base {
			return true
		}
	}
	return false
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
	host, ok := normalizeHost(req.Host)
	if !ok || host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}
	if !isHostAllowed(host) {
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "refused", "host_not_allowlisted")
		writeErrorCode(w, http.StatusForbidden, "host_not_allowlisted", "host is not in the web access allowlist")
		return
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

	// Acquire an advisory transaction lock so the cap check and insert are atomic.
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "agent web access: begin tx failed", "error", err)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "db_begin_failed")
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}
	defer tx.Rollback(r.Context())
	if _, err := tx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext('agent_access_grant_cap'))`); err != nil {
		slog.ErrorContext(r.Context(), "agent web access: advisory lock failed", "error", err)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "db_lock_failed")
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}
	var active int
	if err := tx.QueryRow(r.Context(), `SELECT count(*) FROM agent_access_grant WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`).Scan(&active); err != nil {
		slog.ErrorContext(r.Context(), "agent web access: count failed", "error", err)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "db_count_failed")
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}
	if active >= agentAccessGrantCap {
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "refused", "concurrency_cap_reached")
		writeErrorCode(w, http.StatusTooManyRequests, "concurrency_cap_reached", "too many concurrent web access grants")
		return
	}

	tokenName := "mmx-" + host + "-" + uuidToString(task.ID)
	tok, err := h.CloudflareAccess.CreateServiceToken(r.Context(), tokenName, "1h")
	if err != nil {
		slog.WarnContext(r.Context(), "agent web access: create service token failed", "host", host, "error", err)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "cloudflare_create_failed")
		writeErrorCode(w, http.StatusBadGateway, "cloudflare_create_failed", "failed to create the web access service token")
		return
	}

	// Record active grant.
	var grantID string
	err = tx.QueryRow(r.Context(), `INSERT INTO agent_access_grant (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, expires_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`,
		workspaceUUID, task.ID, task.AgentID, userID, host, tok.ID, tok.ClientID, tok.ExpiresAt).Scan(&grantID)
	if err != nil {
		slog.ErrorContext(r.Context(), "agent web access: grant insert failed", "error", err)
		_ = h.CloudflareAccess.DeleteServiceToken(r.Context(), tok.ID)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "grant_insert_failed")
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}

	// Audit row must be recorded before handing out the credential; fail closed.
	if _, err := tx.Exec(r.Context(), `INSERT INTO agent_access_grant_audit (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, outcome, reason) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		workspaceUUID, task.ID, task.AgentID, userID, host, tok.ID, tok.ClientID, "minted", ""); err != nil {
		slog.ErrorContext(r.Context(), "agent web access: audit insert failed", "error", err)
		_ = h.CloudflareAccess.DeleteServiceToken(r.Context(), tok.ID)
		_, _ = tx.Exec(r.Context(), `DELETE FROM agent_access_grant WHERE id=$1`, grantID)
		auditAccessGrant(r.Context(), h, workspaceUUID, task, host, "", "failed", "audit_insert_failed")
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}

	if err := tx.Commit(r.Context()); err != nil {
		slog.ErrorContext(r.Context(), "agent web access: commit failed", "error", err)
		_ = h.CloudflareAccess.DeleteServiceToken(r.Context(), tok.ID)
		writeError(w, http.StatusInternalServerError, "failed to record the web access grant")
		return
	}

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
			auditAccessGrantWithClient(r.Context(), h, workspaceUUID, task, host, cfTokenID, clientID, "failed", "cloudflare_delete_failed")
			writeErrorCode(w, http.StatusBadGateway, "cloudflare_delete_failed", "failed to delete the web access service token")
			return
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

// RevokeAgentAccessGrantsForTask revokes all active grants for a finished task.
// Best-effort: errors are logged and do not fail the caller.
func (h *Handler) RevokeAgentAccessGrantsForTask(ctx context.Context, taskID string) {
	if h == nil {
		return
	}
	tid, err := util.ParseUUID(taskID)
	if err != nil {
		return
	}
	rows, err := h.DB.Query(ctx, `SELECT id, cf_service_token_id, host, client_id FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, tid)
	if err != nil {
		slog.WarnContext(ctx, "agent web access: list grants for revoke failed", "error", err)
		return
	}
	defer rows.Close()
	type g struct {
		id, cfID, host, clientID string
	}
	var grants []g
	for rows.Next() {
		var gg g
		if err := rows.Scan(&gg.id, &gg.cfID, &gg.host, &gg.clientID); err != nil {
			continue
		}
		grants = append(grants, gg)
	}
	rows.Close()
	for _, gg := range grants {
		if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && gg.cfID != "" {
			if err := h.CloudflareAccess.DeleteServiceToken(ctx, gg.cfID); err != nil {
				slog.WarnContext(ctx, "agent web access: run-end delete failed", "grant", gg.id, "error", err)
				continue
			}
		}
		_, _ = h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1`, gg.id)
		// audit row best-effort (agent_id preserved from grant)
		var ws pgtype.UUID
		var agentID pgtype.UUID
		_ = h.DB.QueryRow(ctx, `SELECT workspace_id, agent_id FROM agent_access_grant WHERE id=$1`, gg.id).Scan(&ws, &agentID)
		_, _ = h.DB.Exec(ctx, `INSERT INTO agent_access_grant_audit (workspace_id, task_id, agent_id, host, cf_service_token_id, client_id, outcome, reason) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			ws, tid, agentID, gg.host, gg.cfID, gg.clientID, "revoked", "run_end")
	}
}

// SweepExpiredAgentAccessGrants deletes expired/orphaned grants whose upstream
// token deletion has not succeeded. Returns count.
func SweepExpiredAgentAccessGrants(ctx context.Context, h *Handler) int {
	if h == nil {
		return 0
	}
	rows, err := h.DB.Query(ctx, `SELECT id, cf_service_token_id FROM agent_access_grant WHERE revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at < now()`)
	if err != nil {
		return 0
	}
	defer rows.Close()
	type g struct {
		id, cfID string
	}
	var grants []g
	for rows.Next() {
		var gg g
		if err := rows.Scan(&gg.id, &gg.cfID); err != nil {
			continue
		}
		grants = append(grants, gg)
	}
	rows.Close()
	n := 0
	for _, gg := range grants {
		if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && gg.cfID != "" {
			_ = h.CloudflareAccess.DeleteServiceToken(ctx, gg.cfID)
		}
		if _, err := h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1`, gg.id); err == nil {
			n++
		}
	}
	return n
}
