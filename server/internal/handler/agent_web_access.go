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
	userUUID := util.ParseUUIDPtr(userID)

	if !isHostAllowed(host) {
		h.auditAccessGrantBestEffort(r.Context(), workspaceUUID, task.ID, task.AgentID, userUUID, host, "", "", agentAccessGrantAuditOutcomeRefused, "host_not_allowlisted")
		writeErrorCode(w, http.StatusForbidden, "host_not_allowed", "host is not in the configured access allowlist")
		return
	}

	if h.CloudflareAccess == nil || !h.CloudflareAccess.Enabled() {
		h.auditAccessGrantBestEffort(r.Context(), workspaceUUID, task.ID, task.AgentID, userUUID, host, "", "", agentAccessGrantAuditOutcomeRefused, "access_not_configured")
		writeErrorCode(w, http.StatusServiceUnavailable, "access_not_configured", "cloudflare access is not configured")
		return
	}
	if h.TxStarter == nil {
		writeErrorCode(w, http.StatusInternalServerError, "tx_unavailable", "could not reserve access grant")
		return
	}

	// Reserve a grant row in one short transaction: advisory lock, cap check,
	// and insert all happen while the lock is held. Commit before the
	// Cloudflare call so the lock is never held across network I/O, and so a
	// crashed issuer leaves a reservation (cf empty) that the sweeper can
	// retire at its placeholder expiry instead of an untracked upstream token.
	reserveTx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not reserve access grant")
		return
	}
	defer func() { _ = reserveTx.Rollback(r.Context()) }()
	if _, err := reserveTx.Exec(r.Context(), `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, util.FormatUUID(workspaceUUID), util.FormatUUID(task.ID)); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "lock_failed", "could not acquire grant lock")
		return
	}
	var activeCount int
	if err := reserveTx.QueryRow(r.Context(), `SELECT count(*) FROM agent_access_grant WHERE workspace_id=$1 AND task_id=$2 AND revoked_at IS NULL`, workspaceUUID, task.ID).Scan(&activeCount); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not check active grants")
		return
	}
	if activeCount >= agentAccessGrantCap {
		_ = reserveTx.Rollback(r.Context())
		h.auditAccessGrantBestEffort(r.Context(), workspaceUUID, task.ID, task.AgentID, userUUID, host, "", "", agentAccessGrantAuditOutcomeRefused, "cap_exceeded")
		writeErrorCode(w, http.StatusForbidden, "grant_cap_exceeded", fmt.Sprintf("task already has %d active access grants (limit %d)", activeCount, agentAccessGrantCap))
		return
	}
	var grantID pgtype.UUID
	if err := reserveTx.QueryRow(r.Context(),
		`INSERT INTO agent_access_grant (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, expires_at)
		 VALUES ($1, $2, $3, $4, $5, '', '', $6) RETURNING id`,
		workspaceUUID, task.ID, task.AgentID, userUUID, host, time.Now().Add(time.Hour),
	).Scan(&grantID); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not reserve access grant")
		return
	}
	if err := reserveTx.Commit(r.Context()); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not reserve access grant")
		return
	}

	tokenName := fmt.Sprintf("agent-%s-%s-%s", util.FormatUUID(workspaceUUID)[:8], util.FormatUUID(task.ID)[:8], host)
	tok, err := h.CloudflareAccess.CreateServiceToken(r.Context(), tokenName, "1h")
	if err != nil {
		h.releaseAgentAccessReservation(r.Context(), grantID)
		h.auditAccessGrantBestEffort(r.Context(), workspaceUUID, task.ID, task.AgentID, userUUID, host, "", "", agentAccessGrantAuditOutcomeFailed, "create_token_failed: "+err.Error())
		writeErrorCode(w, http.StatusBadGateway, "token_create_failed", "could not create access token")
		return
	}

	// Fill the reservation and write the minted audit row in ONE transaction.
	// If either fails, no credential is returned: delete the upstream token
	// (detached context, it self-expires in 1h if the delete also fails),
	// release the reservation, and audit the failure. Fail closed.
	fillErr := func() error {
		tx, err := h.TxStarter.Begin(r.Context())
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(r.Context()) }()
		tag, err := tx.Exec(r.Context(),
			`UPDATE agent_access_grant SET cf_service_token_id=$2, client_id=$3, expires_at=$4 WHERE id=$1 AND revoked_at IS NULL AND cf_service_token_id=''`,
			grantID, tok.ID, tok.ClientID, tok.ExpiresAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("grant reservation %s not fillable", util.FormatUUID(grantID))
		}
		if err := h.auditAccessGrant(r.Context(), tx, workspaceUUID, task.ID, task.AgentID, userUUID, host, tok.ID, tok.ClientID, agentAccessGrantAuditOutcomeMinted, ""); err != nil {
			return err
		}
		return tx.Commit(r.Context())
	}()
	if fillErr != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), agentAccessGrantCleanupTimeout)
		if delErr := h.CloudflareAccess.DeleteServiceToken(cleanupCtx, tok.ID); delErr != nil {
			slog.Warn("agent access grant: failed to delete orphaned token after recording failure", "token_id", tok.ID, "error", delErr)
		}
		h.releaseAgentAccessReservation(cleanupCtx, grantID)
		h.auditAccessGrantBestEffort(cleanupCtx, workspaceUUID, task.ID, task.AgentID, userUUID, host, tok.ID, tok.ClientID, agentAccessGrantAuditOutcomeFailed, "db_record_failed: "+fillErr.Error())
		cleanupCancel()
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not record access grant")
		return
	}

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
	userUUID := util.ParseUUIDPtr(userID)

	var row struct {
		ID        pgtype.UUID        `db:"id"`
		TaskID    pgtype.UUID        `db:"task_id"`
		CfTokenID string             `db:"cf_service_token_id"`
		ClientID  string             `db:"client_id"`
		Host      string             `db:"host"`
		RevokedAt pgtype.Timestamptz `db:"revoked_at"`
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
	if row.CfTokenID != "" {
		if h.CloudflareAccess == nil || !h.CloudflareAccess.Enabled() {
			h.auditAccessGrantBestEffort(cleanupCtx, workspaceUUID, row.TaskID, task.AgentID, userUUID, row.Host, row.CfTokenID, row.ClientID, agentAccessGrantAuditOutcomeFailed, "delete_token_failed: access_not_configured")
			writeErrorCode(w, http.StatusBadGateway, "delete_token_failed", "could not delete upstream access token; grant remains active")
			return
		}
		if err := h.CloudflareAccess.DeleteServiceToken(cleanupCtx, row.CfTokenID); err != nil {
			h.auditAccessGrantBestEffort(cleanupCtx, workspaceUUID, row.TaskID, task.AgentID, userUUID, row.Host, row.CfTokenID, row.ClientID, agentAccessGrantAuditOutcomeFailed, "delete_token_failed: "+err.Error())
			writeErrorCode(w, http.StatusBadGateway, "delete_token_failed", "could not delete upstream access token; grant remains active")
			return
		}
	}

	if _, err := h.DB.Exec(r.Context(), `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, row.ID); err != nil {
		writeErrorCode(w, http.StatusInternalServerError, "db_error", "could not mark grant revoked")
		return
	}
	h.auditAccessGrantBestEffort(r.Context(), workspaceUUID, row.TaskID, task.AgentID, userUUID, row.Host, row.CfTokenID, row.ClientID, agentAccessGrantAuditOutcomeRevoked, "")
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true, "grant_id": util.FormatUUID(row.ID)})
}

func (h *Handler) auditAccessGrant(ctx context.Context, exec dbExecutor, workspaceID pgtype.UUID, taskID pgtype.UUID, agentID pgtype.UUID, userID *pgtype.UUID, host, cfTokenID, clientID, outcome, reason string) error {
	_, err := exec.Exec(ctx,
		`INSERT INTO agent_access_grant_audit (workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id, outcome, reason)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		workspaceID, taskID, agentID, userID, host, cfTokenID, clientID, outcome, reason,
	)
	return err
}

// auditAccessGrantBestEffort writes an audit row and logs (never hides) a
// failure. Used for refused/failed/revoked records where the access decision
// has already failed closed or cleanup already happened; the mint path uses
// auditAccessGrant directly inside its transaction instead.
func (h *Handler) auditAccessGrantBestEffort(ctx context.Context, workspaceID pgtype.UUID, taskID pgtype.UUID, agentID pgtype.UUID, userID *pgtype.UUID, host, cfTokenID, clientID, outcome, reason string) {
	if err := h.auditAccessGrant(ctx, h.DB, workspaceID, taskID, agentID, userID, host, cfTokenID, clientID, outcome, reason); err != nil {
		slog.Warn("agent access grant audit failed", "workspace_id", util.FormatUUID(workspaceID), "task_id", util.FormatUUID(taskID), "host", host, "outcome", outcome, "error", err)
	}
}

// releaseAgentAccessReservation retires a reservation row that never recorded
// an upstream token (cf_service_token_id=”). There is nothing upstream to
// delete for such a row, so marking it revoked is correct.
func (h *Handler) releaseAgentAccessReservation(ctx context.Context, grantID pgtype.UUID) {
	if _, err := h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL AND cf_service_token_id=''`, grantID); err != nil {
		slog.Warn("agent access grant: failed to release reservation", "grant_id", util.FormatUUID(grantID), "error", err)
	}
}

// RevokeAgentAccessGrantsForTask revokes all active grants for a task. It is
// called when a task ends. Each grant is deleted individually; on failure the
// grant is NOT marked revoked and the error is recorded in the audit table.
func (h *Handler) RevokeAgentAccessGrantsForTask(ctx context.Context, taskID pgtype.UUID) {
	if h == nil {
		return
	}
	grants, err := h.loadActiveAgentAccessGrants(ctx, `SELECT id, workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id FROM agent_access_grant WHERE task_id=$1 AND revoked_at IS NULL`, taskID)
	if err != nil {
		slog.Error("agent access grant: task-end load failed", "task_id", util.FormatUUID(taskID), "error", err)
		return
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), agentAccessGrantCleanupTimeout)
	defer cleanupCancel()
	for _, g := range grants {
		h.revokeLoadedGrant(cleanupCtx, g, "task_end")
	}
}

type agentAccessGrantRow struct {
	id        pgtype.UUID
	workspace pgtype.UUID
	taskID    pgtype.UUID
	agentID   pgtype.UUID
	userID    *pgtype.UUID
	host      string
	cfID      string
	clientID  string
}

func (h *Handler) loadActiveAgentAccessGrants(ctx context.Context, query string, args ...any) ([]agentAccessGrantRow, error) {
	rows, err := h.DB.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agentAccessGrantRow
	for rows.Next() {
		var g agentAccessGrantRow
		var userID pgtype.UUID
		if err := rows.Scan(&g.id, &g.workspace, &g.taskID, &g.agentID, &userID, &g.host, &g.cfID, &g.clientID); err != nil {
			return nil, err
		}
		if userID.Valid {
			u := userID
			g.userID = &u
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// revokeLoadedGrant deletes the upstream token for one grant and only then
// marks it revoked. A grant with a recorded cf_service_token_id whose delete
// cannot run (client unconfigured) or fails stays active (revoked_at NULL)
// and is audited failed so the sweeper can retry. A reservation row
// (cf_service_token_id=”) has no upstream token, so it is retired directly.
// reason is recorded on the revoked audit row.
func (h *Handler) revokeLoadedGrant(ctx context.Context, g agentAccessGrantRow, reason string) bool {
	if g.cfID != "" {
		if h.CloudflareAccess == nil || !h.CloudflareAccess.Enabled() {
			h.auditAccessGrantBestEffort(ctx, g.workspace, g.taskID, g.agentID, g.userID, g.host, g.cfID, g.clientID, agentAccessGrantAuditOutcomeFailed, reason+"_delete_failed: access_not_configured")
			return false
		}
		if err := h.CloudflareAccess.DeleteServiceToken(ctx, g.cfID); err != nil {
			h.auditAccessGrantBestEffort(ctx, g.workspace, g.taskID, g.agentID, g.userID, g.host, g.cfID, g.clientID, agentAccessGrantAuditOutcomeFailed, reason+"_delete_failed: "+err.Error())
			return false
		}
	}
	tag, err := h.DB.Exec(ctx, `UPDATE agent_access_grant SET revoked_at=now() WHERE id=$1 AND revoked_at IS NULL`, g.id)
	if err != nil {
		slog.Warn("agent access grant: could not mark revoked", "grant_id", util.FormatUUID(g.id), "error", err)
		return false
	}
	if tag.RowsAffected() == 0 {
		return false
	}
	h.auditAccessGrantBestEffort(ctx, g.workspace, g.taskID, g.agentID, g.userID, g.host, g.cfID, g.clientID, agentAccessGrantAuditOutcomeRevoked, reason)
	return true
}

// SweepExpiredAgentAccessGrants deletes upstream tokens for expired grants
// that were not revoked at task end, and for grants whose task has already
// ended (completed/failed/cancelled) before their expires_at. On delete
// failure it does NOT set revoked_at and audits the failure with the grant
// row's own ids so a later sweep can retry. Query errors are logged, never
// silently swallowed.
func (h *Handler) SweepExpiredAgentAccessGrants(ctx context.Context) int {
	if h == nil {
		return 0
	}
	seen := map[string]bool{}
	var candidates []agentAccessGrantRow
	appendGrants := func(grants []agentAccessGrantRow) {
		for _, g := range grants {
			key := util.FormatUUID(g.id)
			if seen[key] {
				continue
			}
			seen[key] = true
			candidates = append(candidates, g)
		}
	}
	expired, err := h.loadActiveAgentAccessGrants(ctx, `SELECT id, workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id FROM agent_access_grant WHERE revoked_at IS NULL AND expires_at IS NOT NULL AND expires_at < now()`)
	if err != nil {
		slog.Error("agent access grant sweeper: expired load failed", "error", err)
	} else {
		appendGrants(expired)
	}
	ended, err := h.loadActiveAgentAccessGrants(ctx, `SELECT g.id, g.workspace_id, g.task_id, g.agent_id, g.user_id, g.host, g.cf_service_token_id, g.client_id FROM agent_access_grant g
		JOIN agent_task_queue t ON t.id = g.task_id
		WHERE g.revoked_at IS NULL AND g.expires_at IS NOT NULL AND g.expires_at >= now()
		AND t.status IN ('completed','failed','cancelled')`)
	if err != nil {
		slog.Error("agent access grant sweeper: ended-task load failed", "error", err)
	} else {
		appendGrants(ended)
	}
	n := 0
	for _, g := range candidates {
		if h.revokeLoadedGrant(ctx, g, "sweeper") {
			n++
		}
	}
	return n
}

// DeleteWorkspaceAgentAccessGrants deletes all upstream service tokens for
// workspace grants that were never revoked. Called from workspace deletion
// BEFORE the bulk purge removes the grant rows, so upstream credentials do
// not outlive their workspace. On delete failure it does NOT set revoked_at,
// audits the failure with the grant row's own ids, and returns; the purge
// still proceeds (the token self-expires within its TTL).
func (h *Handler) DeleteWorkspaceAgentAccessGrants(ctx context.Context, workspaceID pgtype.UUID) {
	if h == nil {
		return
	}
	grants, err := h.loadActiveAgentAccessGrants(ctx, `SELECT id, workspace_id, task_id, agent_id, user_id, host, cf_service_token_id, client_id FROM agent_access_grant WHERE workspace_id=$1 AND revoked_at IS NULL`, workspaceID)
	if err != nil {
		slog.Error("agent access grant: workspace-delete load failed", "workspace_id", util.FormatUUID(workspaceID), "error", err)
		return
	}
	for _, g := range grants {
		h.revokeLoadedGrant(ctx, g, "workspace_delete")
	}
}
