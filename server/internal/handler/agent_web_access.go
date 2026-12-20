package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
)

// M-940 S2: temporary per-run web access via Cloudflare Access service tokens.
// One token per grant, deleted at run end, configurable TTL backstop.
// Allowlist and base domain are configured via environment variables; no
// hardcoded hostnames.

const (
	agentAccessGrantAuditOutcomeMinted  = "minted"
	agentAccessGrantAuditOutcomeRefused = "refused"
	agentAccessGrantAuditOutcomeFailed  = "failed"
	agentAccessGrantAuditOutcomeRevoked = "revoked"

	maxAgentAccessGrantRequestBytes = 64 << 10
	agentAccessGrantCap             = 10
	// agentAccessGrantCleanupTimeout is the detached context deadline used for
	// cleanup deletes after the handler context has been cancelled.
	agentAccessGrantCleanupTimeout = 30 * time.Second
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

// webAccessAllowlist reads the comma-separated allowlist from the environment.
// Returns nil (fail-closed) when the env var is unset or empty.
func webAccessAllowlist() []string {
	raw := strings.TrimSpace(os.Getenv("MULTICA_AGENT_WEB_ACCESS_ALLOWLIST"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.ToLower(p))
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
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

// isHostAllowed checks the host against the configured allowlist and base domain.
// When no allowlist is configured (env unset), it fails closed and returns false.
// A host matches when it is exactly an allowlisted name, or when it equals
// allowlisted_name + "." + base_domain. Subdomain suffix bypass is rejected.
func isHostAllowed(host string) bool {
	if host == "" {
		return false
	}
	allowed := webAccessAllowlist()
	if allowed == nil {
		return false // fail-closed: no allowlist configured
	}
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

// sanitizeHostForOutput replaces dots with dashes so the host is safe to
// include in CLI output that might be interpreted by a downstream shell.
func sanitizeHostForOutput(host string) string {
	return strings.ReplaceAll(host, ".", "-")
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
		writeErrorCode(w, http.StatusBadRequest, "workspace_required", "X-Workspace-ID is required")
		return
	}
	workspaceUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_workspace", "invalid workspace ID")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAgentAccessGrantRequestBytes)
	var req agentAccessGrantRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}
	host, ok := normalizeHost(req.Host)
	if !ok {
		writeErrorCode(w, http.StatusBadRequest, "invalid_host", "host must be a bare hostname without scheme, port, path, query or fragment")
		return
	}

	// Audit user_id: the agent identity acting through this task token.
	userID := r.Header.Get("X-User-ID")

	if !isHostAllowed(host) {
		h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, task.ID, task.AgentID, userID, host, "", "", agentAccessGrantAuditOutcomeRefused, "host_not_allowlisted")
		writeErrorCode(w, http.StatusForbidden, "host_not_allowed", "host is not in the configured access allowlist")
		return
	}

	// Advisory lock scoped to the cap check only — not held during the Cloudflare API call.
	var locked bool
	if err := h.DB.QueryRow(r.Context(), `SELECT pg_try_advisory_xact_lock(hashtext($1), hashtext($2))`, workspaceID, task.ID.String()).Scan(&locked); err != nil || !locked {
		writeErrorCode(w, http.StatusInternalServerError, "lock_failed", "could not acquire grant lock")
		return
	}

	var activeCount int
	if err := h.DB.QueryRow(r.Context(), `SELECT count(*) FROM agent_access_grant WHERE workspace_id=$1 AND task_id=$2 AND revoked_at IS NULL`, workspaceUUID, task.ID).Scan(&activeCount); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not check active grants")
		return
	}
	if activeCount >= agentAccessGrantCap {
		h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, task.ID, task.AgentID, userID, host, "", "", agentAccessGrantAuditOutcomeRefused, "cap_exceeded")
		writeErrorCode(w, http.StatusForbidden, "grant_cap_exceeded", fmt.Sprintf("task already has %d active access grants (limit %d)", activeCount, agentAccessGrantCap))
		return
	}

	// Advisory lock is no longer needed after the cap check. The Cloudflare API
	// call and DB insert proceed without holding the lock.

	if h.CloudflareAccess == nil || !h.CloudflareAccess.Enabled() {
		writeErrorCode(w, http.StatusServiceUnavailable, "access_not_configured", "cloudflare access is not configured")
		return
	}

	tokenName := fmt.Sprintf("agent-%s-%s-%s", workspaceID[:8], task.ID.String()[:8], host)
	tok, err := h.CloudflareAccess.CreateServiceToken(r.Context(), tokenName, "1h")
	if err != nil {
		h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, task.ID, task.AgentID, userID, host, "", "", agentAccessGrantAuditOutcomeFailed, "create_token_failed: "+err.Error())
		writeErrorCode(w, http.StatusBadGateway, "token_create_failed", "could not create access token")
		return
	}

	var grantID pgtype.UUID
	if err := h.DB.QueryRow(r.Context(),
		`INSERT INTO agent_access_grant (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
		workspaceUUID, task.ID, task.AgentID, util.ParseUUIDPtr(userID), host, tok.ID, tok.ClientID, tok.ExpiresAt,
	).Scan(&grantID); err != nil {
		// DB insert failed — delete the just-created token. Use a detached context
		// with a bounded deadline since r.Context() may already be cancelled.
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), agentAccessGrantCleanupTimeout)
		defer cleanupCancel()
		if delErr := h.CloudflareAccess.DeleteServiceToken(cleanupCtx, tok.ID); delErr != nil {
			slog.Warn("agent access grant: failed to delete orphaned token after DB insert failure",
				"token_id", tok.ID, "error", delErr)
		}
		h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, task.ID, task.AgentID, userID, host, tok.ID, tok.ClientID, agentAccessGrantAuditOutcomeFailed, "db_insert_failed: "+err.Error())
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not record access grant")
		return
	}

	h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, task.ID, task.AgentID, userID, host, tok.ID, tok.ClientID, agentAccessGrantAuditOutcomeMinted, "")

	resp := agentAccessGrant{
		Host:         host,
		ClientID:     tok.ClientID,
		ClientSecret: tok.Secret,
		ExpiresAt:    tok.ExpiresAt.Format(time.RFC3339),
		GrantID:      util.FormatUUID(grantID),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Handler) RevokeAgentAccessGrant(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Actor-Source") != "task_token" {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access revocation requires an agent task token")
		return
	}
	task, ok := h.taskFromRequestHeader(r)
	if !ok || !task.AgentID.Valid {
		writeErrorCode(w, http.StatusForbidden, "task_token_required", "agent web access revocation requires an agent task token")
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeErrorCode(w, http.StatusBadRequest, "workspace_required", "X-Workspace-ID is required")
		return
	}
	workspaceUUID, err := util.ParseUUID(workspaceID)
	if err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_workspace", "invalid workspace ID")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAgentAccessGrantRequestBytes)
	var req agentAccessRevokeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErrorCode(w, http.StatusBadRequest, "invalid_request", "invalid JSON body")
		return
	}

	userID := r.Header.Get("X-User-ID")

	var row struct {
		ID          pgtype.UUID  `db:"id"`
		TaskID      pgtype.UUID  `db:"task_id"`
		CfTokenID   string       `db:"cf_service_token_id"`
		ClientID    string       `db:"client_id"`
		Host        string       `db:"host"`
		RevokedAt   pgtype.Timestamptz `db:"revoked_at"`
	}
	q := `SELECT id, task_id, cf_service_token_id, client_id, host, revoked_at FROM agent_access_grant WHERE workspace_id=$1`
	args := []any{workspaceUUID}
	if req.GrantID != "" {
		q += ` AND id::text=$2`
		args = append(args, req.GrantID)
	} else if req.ClientID != "" {
		q += ` AND client_id=$2`
		args = append(args, req.ClientID)
	} else {
		writeErrorCode(w, http.StatusBadRequest, "missing_identifier", "grant_id or client_id is required")
		return
	}
	q += ` AND revoked_at IS NULL LIMIT 1`

	if err := h.DB.QueryRow(r.Context(), q, args...).Scan(&row.ID, &row.TaskID, &row.CfTokenID, &row.ClientID, &row.Host, &row.RevokedAt); err != nil {
		writeErrorCode(w, http.StatusNotFound, "grant_not_found", "active grant not found")
		return
	}
	if row.TaskID != task.ID {
		writeErrorCode(w, http.StatusForbidden, "grant_not_owned", "grant does not belong to this task")
		return
	}

	// Delete the upstream token using a detached context with a bounded deadline,
	// since the request context may be cancelled. Only set revoked_at after
	// successful deletion so a failed delete does not leave a dangling token.
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), agentAccessGrantCleanupTimeout)
	defer cleanupCancel()
	if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && row.CfTokenID != "" {
		if err := h.CloudflareAccess.DeleteServiceToken(cleanupCtx, row.CfTokenID); err != nil {
			h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, row.TaskID, task.AgentID, userID, row.Host, row.CfTokenID, row.ClientID, agentAccessGrantAuditOutcomeFailed, "delete_token_failed: "+err.Error())
			writeErrorCode(w, http.StatusBadGateway, "delete_token_failed", "could not delete upstream access token; grant remains active")
			return
		}
	}

	if _, err := h.DB.Exec(r.Context(), `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, row.ID); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not mark grant revoked")
		return
	}
	h.auditAccessGrant(r.Context(), h.DB, workspaceUUID, row.TaskID, task.AgentID, userID, row.Host, row.CfTokenID, row.ClientID, agentAccessGrantAuditOutcomeRevoked, "")
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "grant_id": util.FormatUUID(row.ID)})
}

func (h *Handler) auditAccessGrant(ctx context.Context, exec dbExecutor, workspaceID pgtype.UUID, taskID pgtype.UUID, agentID pgtype.UUID, userID string, host, cfTokenID, clientID, outcome, reason string) {
	_, _ = exec.Exec(ctx,
		`INSERT INTO agent_access_grant_audit (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, outcome, reason)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		workspaceID, taskID, agentID, util.ParseUUIDPtr(userID), host, cfTokenID, clientID, outcome, reason,
	)
}

// RevokeAgentAccessGrantsForTask revokes all active grants for a task. It is
// called when a task ends. Each grant is deleted individually; on failure the
// grant is NOT marked revoked and the error is recorded in the audit table.
func (h *Handler) RevokeAgentAccessGrantsForTask(ctx context.Context, taskID pgtype.UUID) {
	if h == nil {
		return
	}
	rows, err := h.DB.Query(ctx, `SELECT id, agent_id, workspace_id, host, cf_service_token_id, client_id FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, taskID)
	if err != nil {
		return
	}
	defer rows.Close()
	type grantRow struct {
		id        pgtype.UUID
		agentID   pgtype.UUID
		workspace pgtype.UUID
		host      string
		cfID      string
		clientID  string
	}
	var grants []grantRow
	for rows.Next() {
		var g grantRow
		if err := rows.Scan(&g.id, &g.agentID, &g.workspace, &g.host, &g.cfID, &g.clientID); err != nil {
			continue
		}
		grants = append(grants, g)
	}
	rows.Close()

	// Use a detached context with a bounded deadline since the caller's context
	// may be cancelled (task end fires from a cancellation path).
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), agentAccessGrantCleanupTimeout)
	defer cleanupCancel()

	for _, g := range grants {
		if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && g.cfID != "" {
			if err := h.CloudflareAccess.DeleteServiceToken(cleanupCtx, g.cfID); err != nil {
				h.auditAccessGrant(cleanupCtx, h.DB, g.workspace, taskID, g.agentID, "", g.host, g.cfID, g.clientID, agentAccessGrantAuditOutcomeFailed, "task_end_delete_failed: "+err.Error())
				continue // do not mark revoked — retry via sweeper
			}
		}
		if _, err := h.DB.Exec(cleanupCtx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, g.id); err == nil {
			h.auditAccessGrant(cleanupCtx, h.DB, g.workspace, taskID, g.agentID, "", g.host, g.cfID, g.clientID, agentAccessGrantAuditOutcomeRevoked, "task_end")
		}
	}
}

// SweepExpiredAgentAccessGrants deletes upstream tokens for expired grants that
// were not revoked at task end. It also sweeps grants for ended tasks before
// their expires_at to prevent indefinite credential survival. On delete failure
// it does NOT set revoked_at and audits the failure so a later sweep can retry.
func (h *Handler) SweepExpiredAgentAccessGrants(ctx context.Context) int {
	if h == nil {
		return 0
	}

	// Part 1: expired grants that were never revoked.
	rows, err := h.DB.Query(ctx, `SELECT id, cf_service_token_id FROM agent_access_grant WHERE revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at < now()`)
	if err != nil {
		return 0
	}
	type grantID struct{ id, cfID string }
	var expired []grantID
	for rows.Next() {
		var g grantID
		if err := rows.Scan(&g.id, &g.cfID); err != nil {
			continue
		}
		expired = append(expired, g)
	}
	rows.Close()

	// Part 2: grants for tasks that have already ended (before their expires_at).
	rows2, err := h.DB.Query(ctx, `SELECT g.id, g.cf_service_token_id FROM agent_access_grant g
		JOIN task t ON t.id = g.task_id
		WHERE g.revoked_at IS NULL AND g.expires_at IS NOT NULL AND g.expires_at >= now()
		AND t.status IN ('done','cancelled')`)
	if err == nil {
		for rows2.Next() {
			var g grantID
			if err := rows2.Scan(&g.id, &g.cfID); err != nil {
				continue
			}
			expired = append(expired, g)
		}
		rows2.Close()
	}

	n := 0
	for _, g := range expired {
		if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && g.cfID != "" {
			if err := h.CloudflareAccess.DeleteServiceToken(ctx, g.cfID); err != nil {
				// Do NOT set revoked_at — leave for retry on next sweep cycle.
				// Audit the failure so operators can investigate.
				h.auditAccessGrant(ctx, h.DB, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}, "", "", g.cfID, "", agentAccessGrantAuditOutcomeFailed, "sweeper_failed: "+err.Error())
				continue
			}
		}
		if _, err := h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, g.id); err == nil {
			n++
		}
	}
	return n
}

// accountIDFromClientID extracts the CF account ID from a service token's client
// ID, which is encoded as "<account_id>" by the Cloudflare Access API.
func accountIDFromClientID(clientID string) string {
	return strings.TrimSpace(clientID)
}

// DeleteWorkspaceAgentAccessGrants deletes all upstream service tokens for
// workspace grants that were never revoked. Called from the workspace-delete
// sweeper to prevent orphaned credentials. Uses a detached context and does NOT
// set revoked_at on delete failure so a later sweep can retry.
func (h *Handler) DeleteWorkspaceAgentAccessGrants(ctx context.Context, workspaceID pgtype.UUID) {
	if h == nil {
		return
	}
	rows, err := h.DB.Query(ctx, `SELECT id, cf_service_token_id FROM agent_access_grant WHERE workspace_id=$1 AND revoked_at IS NULL`, workspaceID)
	if err != nil {
		return
	}
	defer rows.Close()
	type g struct{ id, cfID string }
	var grants []g
	for rows.Next() {
		var gg g
		if err := rows.Scan(&gg.id, &gg.cfID); err != nil {
			continue
		}
		grants = append(grants, gg)
	}
	rows.Close()
	for _, gg := range grants {
		if h.CloudflareAccess != nil && h.CloudflareAccess.Enabled() && gg.cfID != "" {
			if err := h.CloudflareAccess.DeleteServiceToken(ctx, gg.cfID); err != nil {
				slog.Warn("agent access grant: workspace delete failed to delete token",
					"grant_id", gg.id, "token_id", gg.cfID, "error", err)
				continue // do not set revoked_at
			}
		}
		if _, err := h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, gg.id); err == nil {
			h.auditAccessGrant(ctx, h.DB, workspaceID, pgtype.UUID{}, pgtype.UUID{}, "", "", gg.cfID, "", agentAccessGrantAuditOutcomeRevoked, "workspace_delete")
		}
	}
}