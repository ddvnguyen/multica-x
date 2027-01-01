package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// InitMMXFeatureFlags wraps base with DB-backed mmx_* overrides, loads any
// persisted overrides from pool, starts a periodic reloader so multi-replica
// servers converge and transient startup load failures recover, and records
// the running server build identity.
func InitMMXFeatureFlags(ctx context.Context, pool *pgxpool.Pool, base *featureflag.Service, version, commit string) *featureflag.Service {
	SetMMXBuildInfo(version, commit)
	wrapped, provider := featureflags.WrapServiceWithMmxOverrides(base)
	LoadMMXFlagOverrides(ctx, pool, provider)
	StartMMXFlagOverrideReloader(ctx, pool, provider, defaultMMXFlagReloadInterval)
	return wrapped
}

const defaultMMXFlagReloadInterval = 15 * time.Second

// StartMMXFlagOverrideReloader periodically refreshes mmx_feature_flag_override
// rows into provider. On any DB error LoadMMXFlagOverrides keeps the previous
// in-memory snapshot intact so disabled flags never silently flip back ON.
func StartMMXFlagOverrideReloader(ctx context.Context, pool *pgxpool.Pool, provider *featureflags.MmxOverrideProvider, interval time.Duration) {
	if pool == nil || provider == nil || interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				LoadMMXFlagOverrides(ctx, pool, provider)
			}
		}
	}()
}

type mmxBuildInfo struct {
	Version   string
	Commit    string
	StartedAt time.Time
}

var (
	mmxBuildMu   sync.RWMutex
	mmxBuildData = mmxBuildInfo{StartedAt: time.Now().UTC()}
)

// SetMMXBuildInfo records the stamped server build version and commit SHA
// for Settings → Features & Releases (M-1312).
func SetMMXBuildInfo(version, commit string) {
	mmxBuildMu.Lock()
	mmxBuildData = mmxBuildInfo{
		Version:   strings.TrimSpace(version),
		Commit:    strings.TrimSpace(commit),
		StartedAt: time.Now().UTC(),
	}
	mmxBuildMu.Unlock()
}

func getMMXBuildInfo() mmxBuildInfo {
	mmxBuildMu.RLock()
	defer mmxBuildMu.RUnlock()
	return mmxBuildData
}

// LoadMMXFlagOverrides loads persisted rows from mmx_feature_flag_override into
// provider. Errors are logged and do not prevent server startup.
func LoadMMXFlagOverrides(ctx context.Context, pool *pgxpool.Pool, provider *featureflags.MmxOverrideProvider) {
	if pool == nil || provider == nil {
		return
	}
	rows, err := pool.Query(ctx, `
		SELECT flag_key, enabled, COALESCE(updated_by::text, ''), updated_at
		FROM mmx_feature_flag_override
	`)
	if err != nil {
		slog.Warn("mmx feature flag overrides load failed; using defaults/env", "error", err)
		return
	}
	defer rows.Close()

	var records []featureflags.MmxOverrideRecord
	for rows.Next() {
		var r featureflags.MmxOverrideRecord
		if err := rows.Scan(&r.FlagKey, &r.Enabled, &r.UpdatedBy, &r.UpdatedAt); err != nil {
			slog.Warn("mmx feature flag override scan failed", "error", err)
			return
		}
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		slog.Warn("mmx feature flag override rows error", "error", err)
		return
	}
	prev := provider.Snapshot()
	changed := len(prev) != len(records)
	if !changed {
		for _, r := range records {
			p, ok := prev[r.FlagKey]
			if !ok || p.Enabled != r.Enabled || !p.UpdatedAt.Equal(r.UpdatedAt) {
				changed = true
				break
			}
		}
	}
	provider.ReplaceAll(records)
	if changed {
		slog.Info("mmx feature flag overrides loaded", "count", len(records))
	} else {
		slog.Debug("mmx feature flag overrides unchanged", "count", len(records))
	}
}

// RegisterMMXFeatureFlagRoutes mounts Owner feature-flag and release visibility
// endpoints (M-1312) inside the workspace-authenticated API router.
func (h *Handler) RegisterMMXFeatureFlagRoutes(r chi.Router) {
	r.Get("/mmx/feature-flags", h.ListMMXFeatureFlags)
	r.With(RequireHumanActor).Put("/mmx/feature-flags/{key}", h.UpdateMMXFeatureFlag)
	r.Get("/mmx/releases/status", h.GetMMXReleaseStatus)
	r.Get("/mmx/releases/queue", h.ListMMXReleaseQueue)
}

type mmxFeatureFlagsResponse struct {
	Flags   []featureflags.MmxFlagState `json:"flags"`
	CanEdit bool                        `json:"can_edit"`
}

const defaultMMXFlagAdminWorkspaceID = "98a1c260-dc0a-469d-8f4f-27c35c5a56cb"

func mmxFlagAdminWorkspaceID() string {
	if v := strings.TrimSpace(os.Getenv("MMX_FLAG_ADMIN_WORKSPACE_ID")); v != "" {
		return v
	}
	return defaultMMXFlagAdminWorkspaceID
}

func isMMXFlagAdminWorkspace(workspaceID string) bool {
	if workspaceID == "" {
		return false
	}
	return strings.EqualFold(mmxFlagAdminWorkspaceID(), strings.TrimSpace(workspaceID))
}

func (h *Handler) resolveMMXWorkspaceID(r *http.Request) string {
	if wsID := ctxWorkspaceID(r.Context()); wsID != "" {
		return wsID
	}
	if m, ok := ctxMember(r.Context()); ok {
		return uuidToString(m.WorkspaceID)
	}
	return ""
}

func (h *Handler) canEditMMXFeatureFlags(r *http.Request, workspaceID string) bool {
	if isMachineCredentialActor(r) || !isMMXFlagAdminWorkspace(workspaceID) {
		return false
	}
	if m, ok := ctxMember(r.Context()); ok {
		return m.Role == "owner"
	}
	if h.DB == nil || workspaceID == "" {
		return false
	}
	userID := requestUserID(r)
	if userID == "" {
		return false
	}
	var role string
	err := h.DB.QueryRow(r.Context(),
		`SELECT role FROM member WHERE workspace_id = $1::uuid AND user_id = $2::uuid`,
		workspaceID, userID,
	).Scan(&role)
	return err == nil && role == "owner"
}

func (h *Handler) requireMMXFlagAdminOwner(w http.ResponseWriter, r *http.Request) (string, bool) {
	if isMachineCredentialActor(r) {
		writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		return "", false
	}
	workspaceID := h.resolveMMXWorkspaceID(r)
	if !h.canEditMMXFeatureFlags(r, workspaceID) {
		writeError(w, http.StatusForbidden, "only the owner of the configured admin workspace can access features and releases")
		return "", false
	}
	return workspaceID, true
}

// ListMMXFeatureFlags returns all mmx_* feature flags with metadata, default,
// env kill-switch state, DB override, and effective live state.
func (h *Handler) ListMMXFeatureFlags(w http.ResponseWriter, r *http.Request) {
	workspaceID := h.resolveMMXWorkspaceID(r)
	states := featureflags.BuildMmxFlagStates(r.Context(), h.FeatureFlags)
	writeJSON(w, http.StatusOK, mmxFeatureFlagsResponse{
		Flags:   states,
		CanEdit: h.canEditMMXFeatureFlags(r, workspaceID),
	})
}

type updateMMXFeatureFlagRequest struct {
	Enabled *bool `json:"enabled"`
}

// UpdateMMXFeatureFlag persists or clears a DB override for one mmx_* flag.
// Only a human workspace Owner of MMX_FLAG_ADMIN_WORKSPACE_ID may mutate flags;
// non-Owners, other workspaces, and agent/machine credentials receive HTTP 403.
func (h *Handler) UpdateMMXFeatureFlag(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireMMXFlagAdminOwner(w, r); !ok {
		return
	}

	key := strings.TrimSpace(chi.URLParam(r, "key"))
	meta, ok := featureflags.LookupMmxFlagMeta(key)
	if !ok {
		writeError(w, http.StatusNotFound, "unknown mmx feature flag: "+key)
		return
	}

	var req updateMMXFeatureFlagRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	ov := featureflags.UnwrapMmxOverrideProvider(h.FeatureFlags)
	if ov == nil {
		writeError(w, http.StatusServiceUnavailable, "feature flag override store is not initialized")
		return
	}

	now := time.Now().UTC()
	userID := strings.TrimSpace(requestUserID(r))

	if req.Enabled == nil {
		if h.DB != nil {
			if _, err := h.DB.Exec(r.Context(),
				`DELETE FROM mmx_feature_flag_override WHERE flag_key = $1`,
				meta.Key,
			); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to clear feature flag override")
				return
			}
		}
		ov.Delete(meta.Key)
	} else {
		var updatedBy pgtype.UUID
		if userID != "" {
			_ = updatedBy.Scan(userID)
		}
		if h.DB != nil {
			if _, err := h.DB.Exec(r.Context(), `
				INSERT INTO mmx_feature_flag_override (flag_key, enabled, updated_by, updated_at)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (flag_key) DO UPDATE SET
					enabled = EXCLUDED.enabled,
					updated_by = EXCLUDED.updated_by,
					updated_at = EXCLUDED.updated_at
			`, meta.Key, *req.Enabled, updatedBy, now); err != nil {
				writeError(w, http.StatusInternalServerError, "failed to persist feature flag override")
				return
			}
		}
		ov.Set(featureflags.MmxOverrideRecord{
			FlagKey:   meta.Key,
			Enabled:   *req.Enabled,
			UpdatedBy: userID,
			UpdatedAt: now,
		})
	}

	states := featureflags.BuildMmxFlagStates(r.Context(), h.FeatureFlags)
	var updated featureflags.MmxFlagState
	for _, s := range states {
		if s.Key == meta.Key {
			updated = s
			break
		}
	}
	writeJSON(w, http.StatusOK, updated)
}

type mmxEnvHealth struct {
	Label      string `json:"label"`
	Configured bool   `json:"configured"`
	Reachable  bool   `json:"reachable"`
	URL        string `json:"url,omitempty"`
	Version    string `json:"version,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Error      string `json:"error,omitempty"`
}

type mmxReleaseStatusResponse struct {
	CurrentEnv string         `json:"current_env"`
	Version    string         `json:"version"`
	Commit     string         `json:"commit"`
	StartedAt  string         `json:"started_at"`
	Targets    []mmxEnvHealth `json:"targets"`
}

func probeMMXHealth(ctx context.Context, label, rawURL string) mmxEnvHealth {
	target := mmxEnvHealth{
		Label:      label,
		Configured: strings.TrimSpace(rawURL) != "",
		URL:        strings.TrimSpace(rawURL),
	}
	if !target.Configured {
		return target
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target.URL, nil)
	if err != nil {
		target.Error = "invalid URL"
		return target
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		target.Error = err.Error()
		return target
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		target.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return target
	}
	var payload struct {
		Status  string `json:"status"`
		Version string `json:"version"`
		Commit  string `json:"commit"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		target.Error = "invalid health JSON"
		return target
	}
	target.Reachable = true
	target.Version = payload.Version
	target.Commit = payload.Commit
	return target
}

// GetMMXReleaseStatus returns the running server build identity and optional
// health probes for lane (dsh-z) and production (dsh-x) endpoints.
// Restricted to the human owner of MMX_FLAG_ADMIN_WORKSPACE_ID because target
// URLs and error strings may disclose internal topology.
func (h *Handler) GetMMXReleaseStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireMMXFlagAdminOwner(w, r); !ok {
		return
	}
	info := getMMXBuildInfo()
	currentEnv := strings.TrimSpace(os.Getenv("MMX_ENV_LABEL"))
	if currentEnv == "" {
		currentEnv = "current"
	}
	targets := []mmxEnvHealth{
		probeMMXHealth(r.Context(), "dsh-z (lane)", os.Getenv("MMX_LANE_HEALTH_URL")),
		probeMMXHealth(r.Context(), "dsh-x (prod)", os.Getenv("MMX_PROD_HEALTH_URL")),
	}
	writeJSON(w, http.StatusOK, mmxReleaseStatusResponse{
		CurrentEnv: currentEnv,
		Version:    info.Version,
		Commit:     info.Commit,
		StartedAt:  info.StartedAt.Format(time.RFC3339),
		Targets:    targets,
	})
}

type mmxReleaseQueueItem struct {
	ID          string    `json:"id"`
	Identifier  string    `json:"identifier"`
	Title       string    `json:"title"`
	Priority    string    `json:"priority"`
	UpdatedAt   time.Time `json:"updated_at"`
	ReleaseNote string    `json:"release_note"`
}

type mmxReleaseQueueResponse struct {
	Items []mmxReleaseQueueItem `json:"items"`
}

// ListMMXReleaseQueue returns recent in_review issues carrying a "Release:"
// action in title, description, or comments so Owner can track pending
// lane-to-prod promotions without sifting through all historical in_review cards.
func (h *Handler) ListMMXReleaseQueue(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := h.requireMMXFlagAdminOwner(w, r)
	if !ok {
		return
	}
	if workspaceID == "" || h.DB == nil {
		writeJSON(w, http.StatusOK, mmxReleaseQueueResponse{Items: []mmxReleaseQueueItem{}})
		return
	}

	rows, err := h.DB.Query(r.Context(), `
		SELECT
			i.id::text,
			w.issue_prefix || '-' || i.number::text AS identifier,
			i.title,
			i.priority,
			i.updated_at,
			COALESCE(
				(SELECT c.content FROM comment c
				 WHERE c.issue_id = i.id AND c.content ILIKE '%Release:%'
				 ORDER BY c.created_at DESC LIMIT 1),
				i.description,
				''
			) AS release_text
		FROM issue i
		JOIN workspace w ON w.id = i.workspace_id
		WHERE i.workspace_id = $1::uuid
		  AND i.status = 'in_review'
		  AND (
			i.title ILIKE '%Release:%'
			OR COALESCE(i.description, '') ILIKE '%Release:%'
			OR EXISTS (
				SELECT 1 FROM comment c
				WHERE c.issue_id = i.id AND c.content ILIKE '%Release:%'
			)
		  )
		ORDER BY i.updated_at DESC
		LIMIT 30
	`, workspaceID)
	if err != nil && !errors.Is(err, context.Canceled) {
		writeError(w, http.StatusInternalServerError, "failed to load release queue")
		return
	}
	if err != nil {
		return
	}
	defer rows.Close()

	items := make([]mmxReleaseQueueItem, 0)
	for rows.Next() {
		var item mmxReleaseQueueItem
		var rawText string
		if err := rows.Scan(&item.ID, &item.Identifier, &item.Title, &item.Priority, &item.UpdatedAt, &rawText); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read release queue row")
			return
		}
		item.ReleaseNote = extractReleaseLine(rawText)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to iterate release queue")
		return
	}
	writeJSON(w, http.StatusOK, mmxReleaseQueueResponse{Items: items})
}

func extractReleaseLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.Contains(strings.ToLower(trimmed), "release:") {
			if len(trimmed) > 220 {
				return trimmed[:220] + "…"
			}
			return trimmed
		}
	}
	trimmed := strings.TrimSpace(text)
	if len(trimmed) > 160 {
		return trimmed[:160] + "…"
	}
	return trimmed
}
