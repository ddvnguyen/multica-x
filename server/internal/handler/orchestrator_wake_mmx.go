package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// RegisterOrchestratorWakeRoutes mounts M-1208 routes under the workspace router,
// gated by RequireMmxOrchestratorWake (404 when mmx_orchestrator_wake is off).
func (h *Handler) RegisterOrchestratorWakeRoutes(r chi.Router) {
	r.With(h.RequireMmxOrchestratorWake).Post("/mmx/orchestrator-wake", h.CreateOrchestratorWake)
	r.With(h.RequireMmxOrchestratorWake).Get("/mmx/orchestrator-wake/batch", h.ListOrchestratorWakeBatch)
	r.With(h.RequireMmxOrchestratorWake).Post("/mmx/orchestrator-wake/batch/{action}", h.ActionOrchestratorWakeBatch)
	r.With(h.RequireMmxOrchestratorWake).Put("/mmx/orchestrator-config", h.PutOrchestratorConfig)
	r.With(h.RequireMmxOrchestratorWake).Put("/mmx/autopilots/{autopilotId}/session-policy", h.PutAutopilotSessionPolicy)
}

type createOrchestratorWakeRequest struct {
	Issue       string `json:"issue"`
	Kind        string `json:"kind"`
	Condition   string `json:"condition"`
	TargetAgent string `json:"target_agent,omitempty"`
	TimeoutMin  int    `json:"timeout_min,omitempty"`
	Urgency     string `json:"urgency,omitempty"`
	Note        string `json:"note,omitempty"`
}

// CreateOrchestratorWake handles POST /api/workspaces/{id}/mmx/orchestrator-wake.
func (h *Handler) CreateOrchestratorWake(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "id")
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	var req createOrchestratorWakeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	issueID, err := h.resolveWakeIssueID(r.Context(), wsUUID, req.Issue)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var targetAgent pgtype.UUID
	if strings.TrimSpace(req.TargetAgent) != "" {
		targetAgent, ok = parseUUIDOrBadRequest(w, req.TargetAgent, "target_agent")
		if !ok {
			return
		}
	}
	var srcAgent, srcTask pgtype.UUID
	if tokTask := requestTaskID(r); tokTask != "" {
		if tUUID, err := parseUUIDStrict(tokTask); err == nil {
			srcTask = tUUID
			if t, err := h.Queries.GetAgentTask(r.Context(), tUUID); err == nil {
				srcAgent = t.AgentID
			}
		}
	}
	res, err := service.EnqueueOrchestratorWake(r.Context(), h.TxStarter, wsUUID, service.WakeOrchestratorInput{
		IssueID:       issueID,
		Kind:          req.Kind,
		Condition:     req.Condition,
		TargetAgentID: targetAgent,
		TimeoutMin:    req.TimeoutMin,
		Urgency:       req.Urgency,
		Note:          req.Note,
		SourceAgentID: srcAgent,
		SourceTaskID:  srcTask,
		OriginatorID:  parseUUID(userID),
	})
	if err != nil {
		switch {
		case errors.Is(err, service.ErrWakeInputInvalid):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, service.ErrOrchestratorNotFound), errors.Is(err, service.ErrOrchestratorAmbiguous):
			writeError(w, http.StatusConflict, err.Error())
		default:
			slog.Error("create orchestrator wake failed", "workspace_id", workspaceID, "error", err)
			writeError(w, http.StatusInternalServerError, "failed to enqueue orchestrator wake")
		}
		return
	}
	if res.Mode == "supplement" && res.NotifyTask.Valid {
		h.signalTaskSupplement(r.Context(), res.NotifyRuntime, res.NotifyTask)
	}
	if res.CreatedTask != nil && h.TaskService != nil {
		h.TaskService.NotifyTaskEnqueued(r.Context(), *res.CreatedTask)
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *Handler) resolveWakeIssueID(ctx context.Context, ws pgtype.UUID, raw string) (pgtype.UUID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return pgtype.UUID{}, errors.New("issue is required")
	}
	var id pgtype.UUID
	if u, err := parseUUIDStrict(raw); err == nil {
		err := h.DB.QueryRow(ctx, `SELECT id FROM issue WHERE id = $1 AND workspace_id = $2 LIMIT 1`, u, ws).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return pgtype.UUID{}, errors.New("issue not found in workspace")
		}
		return id, err
	}
	idx := strings.LastIndex(raw, "-")
	if idx <= 0 || idx == len(raw)-1 {
		return pgtype.UUID{}, errors.New("issue must be a UUID or PREFIX-NUMBER identifier")
	}
	prefix := strings.ToUpper(strings.TrimSpace(raw[:idx]))
	num, err := strconv.Atoi(strings.TrimSpace(raw[idx+1:]))
	if err != nil || num <= 0 {
		return pgtype.UUID{}, errors.New("issue identifier number must be a positive integer")
	}
	err = h.DB.QueryRow(ctx, `
		SELECT i.id
		FROM issue i
		JOIN workspace w ON w.id = i.workspace_id
		WHERE i.workspace_id = $1
		  AND UPPER(w.issue_prefix) = $2
		  AND i.number = $3
		LIMIT 1
	`, ws, prefix, num).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return pgtype.UUID{}, errors.New("issue not found in workspace")
	}
	return id, err
}

// ListOrchestratorWakeBatch handles GET /api/workspaces/{id}/mmx/orchestrator-wake/batch.
func (h *Handler) ListOrchestratorWakeBatch(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "id")
	if !ok {
		return
	}
	if !h.requireOrchestratorOrOwner(w, r, wsUUID) {
		return
	}
	var statuses []string
	if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
		for _, s := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(s); t != "" {
				statuses = append(statuses, t)
			}
		}
	}
	items, err := service.ListWakeBatchItems(r.Context(), h.DB, wsUUID, statuses)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list wake batch")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

type actionOrchestratorWakeBatchRequest struct {
	ItemIDs      []string `json:"item_ids"`
	DeferMinutes int      `json:"defer_minutes,omitempty"`
	Note         string   `json:"note,omitempty"`
}

// ActionOrchestratorWakeBatch handles POST /api/workspaces/{id}/mmx/orchestrator-wake/batch/{action}.
func (h *Handler) ActionOrchestratorWakeBatch(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "id")
	if !ok {
		return
	}
	if !h.requireOrchestratorOrOwner(w, r, wsUUID) {
		return
	}
	action := chi.URLParam(r, "action")
	var req actionOrchestratorWakeBatchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ids := make([]pgtype.UUID, 0, len(req.ItemIDs))
	for _, raw := range req.ItemIDs {
		u, err := parseUUIDStrict(strings.TrimSpace(raw))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid item_id")
			return
		}
		ids = append(ids, u)
	}
	affected, err := service.ApplyWakeBatchAction(r.Context(), h.DB, wsUUID, action, ids, req.DeferMinutes, req.Note)
	if err != nil {
		if errors.Is(err, service.ErrWakeInputInvalid) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to update wake batch")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"action": action, "affected": affected})
}

type putOrchestratorConfigRequest struct {
	OrchestratorAgentID string `json:"orchestrator_agent_id"`
	DefaultUrgency      string `json:"default_urgency,omitempty"`
}

// PutOrchestratorConfig handles PUT /api/workspaces/{id}/mmx/orchestrator-config.
func (h *Handler) PutOrchestratorConfig(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "id")
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireWorkspaceOwner(w, r, wsUUID, parseUUID(userID)) {
		return
	}
	var req putOrchestratorConfigRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	agentUUID, ok := parseUUIDOrBadRequest(w, req.OrchestratorAgentID, "orchestrator_agent_id")
	if !ok {
		return
	}
	if err := service.UpsertOrchestratorConfig(r.Context(), h.DB, wsUUID, agentUUID, req.DefaultUrgency); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

type putAutopilotSessionPolicyRequest struct {
	Mode         string `json:"mode"`
	SessionGroup string `json:"session_group,omitempty"`
}

// PutAutopilotSessionPolicy handles PUT /api/workspaces/{id}/mmx/autopilots/{autopilotId}/session-policy.
func (h *Handler) PutAutopilotSessionPolicy(w http.ResponseWriter, r *http.Request) {
	workspaceID := chi.URLParam(r, "id")
	wsUUID, ok := parseUUIDOrBadRequest(w, workspaceID, "id")
	if !ok {
		return
	}
	apUUID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "autopilotId"), "autopilotId")
	if !ok {
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireWorkspaceOwner(w, r, wsUUID, parseUUID(userID)) {
		return
	}
	var req putAutopilotSessionPolicyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := service.UpsertAutopilotSessionOverride(r.Context(), h.DB, service.AutopilotSessionOverride{
		AutopilotID:  apUUID,
		WorkspaceID:  wsUUID,
		Mode:         strings.TrimSpace(req.Mode),
		SessionGroup: strings.TrimSpace(req.SessionGroup),
	}); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (h *Handler) requireWorkspaceOwner(w http.ResponseWriter, r *http.Request, ws, userID pgtype.UUID) bool {
	m, err := h.Queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID:      userID,
		WorkspaceID: ws,
	})
	if err != nil || m.Role != "owner" {
		writeError(w, http.StatusForbidden, "workspace owner required")
		return false
	}
	return true
}

func (h *Handler) requireOrchestratorOrOwner(w http.ResponseWriter, r *http.Request, ws pgtype.UUID) bool {
	if tokTask := requestTaskID(r); tokTask != "" {
		if tUUID, err := parseUUIDStrict(tokTask); err == nil {
			if t, err := h.Queries.GetAgentTask(r.Context(), tUUID); err == nil {
				orchID, err := service.ResolveOrchestratorAgentID(r.Context(), h.DB, ws)
				if err == nil && t.AgentID == orchID {
					return true
				}
			}
		}
		writeError(w, http.StatusForbidden, service.ErrWakeBatchForbidden.Error())
		return false
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return false
	}
	return h.requireWorkspaceOwner(w, r, ws, parseUUID(userID))
}

func requestTaskID(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Task-ID")); v != "" {
		return v
	}
	return strings.TrimSpace(r.Header.Get("X-Multica-Task-ID"))
}

// isOrchestratorAutopilotOrWakeTask reports whether task is either a direct
// mmx_orchestrator_wake task or a run_only autopilot task belonging to the
// workspace Orchestrator.
func (h *Handler) isOrchestratorAutopilotOrWakeTask(ctx context.Context, task *db.AgentTaskQueue, ws pgtype.UUID) bool {
	if task == nil || !ws.Valid {
		return false
	}
	if service.IsOrchestratorWakeTask(task.Context) {
		return true
	}
	if task.AutopilotRunID.Valid && !task.IssueID.Valid && !task.ChatSessionID.Valid {
		orchID, err := service.ResolveOrchestratorAgentID(ctx, h.DB, ws)
		return err == nil && task.AgentID == orchID
	}
	return false
}

// mmxResolveDirectWakeWorkspace populates resp.WorkspaceID for direct
// mmx_orchestrator_wake tasks before the catch-all workspace mismatch gate.
func (h *Handler) mmxResolveDirectWakeWorkspace(task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if task == nil || resp == nil || resp.WorkspaceID != "" {
		return
	}
	if wsID, ok := service.ParseOrchestratorWakeWorkspaceID(task.Context); ok {
		resp.WorkspaceID = wsID
	}
}

// mmxApplyOrchestratorClaim handles M-1208 claim-time work:
//  1. Sets resp.WakeToolsMode (worker vs orchestrator) when mmx_orchestrator_wake is ON.
//  2. Drains pending wake batch items for Orchestrator wake/run_only tasks.
//  3. Resolves scope=autopilot warm session reuse when mmx_session_policy is ON.
func (h *Handler) mmxApplyOrchestratorClaim(ctx context.Context, task *db.AgentTaskQueue, resp *AgentTaskResponse) {
	if task == nil || resp == nil {
		return
	}
	wsUUID, err := parseUUIDStrict(resp.WorkspaceID)
	if err != nil {
		return
	}
	isOrchTask := h.isOrchestratorAutopilotOrWakeTask(ctx, task, wsUUID)

	if h.mmxOrchestratorWakeEnabled(ctx) {
		if isOrchTask {
			resp.WakeToolsMode = "orchestrator"
			if payload, err := service.DrainPendingWakeBatchForClaim(ctx, h.TxStarter, wsUUID, task.ID); err == nil && payload != "" {
				resp.OrchestratorWakeBatch = payload
			} else if err != nil {
				slog.Warn("orchestrator wake batch drain failed", "task_id", uuidToString(task.ID), "error", err)
			}
		} else if task.IssueID.Valid {
			resp.WakeToolsMode = "worker"
		}
	}

	// Autopilot session reuse (scope="autopilot") gated on mmx_session_policy.
	if !h.mmxSessionPolicyEnabled(ctx) || resp.EffectiveSessionPolicy == nil || !resp.EffectiveSessionPolicy.AutopilotScope() {
		return
	}
	if !task.AutopilotRunID.Valid && !service.IsOrchestratorWakeTask(task.Context) {
		return
	}
	if task.IssueID.Valid || task.ChatSessionID.Valid {
		return
	}
	var apUUID pgtype.UUID
	if resp.AutopilotID != "" {
		if u, err := parseUUIDStrict(resp.AutopilotID); err == nil {
			apUUID = u
		}
	}
	override, err := service.GetAutopilotSessionOverride(ctx, h.DB, apUUID)
	if err != nil {
		slog.Warn("autopilot session override load failed", "task_id", uuidToString(task.ID), "error", err)
		return
	}
	key := service.ResolveAutopilotSessionKey(apUUID, service.IsOrchestratorWakeTask(task.Context), override)
	if key == "" {
		return
	}
	resp.AutopilotSessionKey = key
	state, err := service.LoadAutopilotSessionState(ctx, h.DB, wsUUID, task.AgentID, key)
	if err != nil {
		slog.Warn("autopilot session state load failed", "task_id", uuidToString(task.ID), "error", err)
		return
	}
	fp, err := service.ComputeAutopilotPromptFingerprint(ctx, h.DB, apUUID, task.AgentID)
	if err != nil {
		slog.Warn("autopilot prompt fingerprint failed", "task_id", uuidToString(task.ID), "error", err)
	}
	overrideMode := ""
	if override != nil {
		overrideMode = override.Mode
	}
	provider := h.taskRuntimeProvider(ctx, task.RuntimeID)
	model := ""
	if task.ModelOverride.Valid {
		model = task.ModelOverride.String
	}
	decision := service.EvaluateAutopilotSessionReuse(state, service.AutopilotSessionEvalInput{
		Now:                time.Now().UTC(),
		Policy:             *resp.EffectiveSessionPolicy,
		OverrideMode:       overrideMode,
		ForceFresh:         task.ForceFreshSession,
		RuntimeID:          task.RuntimeID,
		Model:              model,
		CurrentFingerprint: fp,
		Provider:           provider,
	})
	if decision.Reuse {
		resp.PriorSessionID = decision.PriorSessionID
		resp.PriorWorkDir = decision.PriorWorkDir
		resp.PriorSessionModel = decision.PriorModel
		resp.PriorSessionContextTokens = decision.PriorContextToks
		if !decision.PriorEndedAt.IsZero() {
			resp.PriorSessionEndedAt = decision.PriorEndedAt.UTC().Format(time.RFC3339)
		}
	}
	if decision.ContextCeilingCap > 0 && resp.EffectiveSessionPolicy != nil {
		cur := resp.EffectiveSessionPolicy.ContextCeiling()
		if decision.ContextCeilingCap < cur {
			capVal := decision.ContextCeilingCap
			polCopy := *resp.EffectiveSessionPolicy
			polCopy.ContextCeilingTokens = &capVal
			resp.EffectiveSessionPolicy = &polCopy
		}
	}
}

// mmxNegotiateOrchestratorSupplement persists task-supplement-v1 for
// Orchestrator run_only/wake tasks when mmx_orchestrator_wake is ON.
func (h *Handler) mmxNegotiateOrchestratorSupplement(ctx context.Context, task *db.AgentTaskQueue, workspaceID string, offered []string, resp *AgentTaskResponse) {
	if !h.mmxOrchestratorWakeEnabled(ctx) || task == nil || resp == nil {
		return
	}
	if task.IssueID.Valid || task.ChatSessionID.Valid {
		return
	}
	wsUUID, err := parseUUIDStrict(workspaceID)
	if err != nil || !h.isOrchestratorAutopilotOrWakeTask(ctx, task, wsUUID) {
		return
	}
	if !slices.Contains(offered, protocol.DaemonCapabilityTaskSupplementV1) {
		return
	}
	if _, err := h.DB.Exec(ctx, `
		INSERT INTO task_supplement_capability (task_id, workspace_id, capability)
		VALUES ($1, $2, $3)
		ON CONFLICT (task_id) DO NOTHING
	`, task.ID, wsUUID, protocol.DaemonCapabilityTaskSupplementV1); err != nil {
		slog.Warn("orchestrator wake: persist supplement capability failed", "task_id", uuidToString(task.ID), "error", err)
		return
	}
	resp.SupplementCapability = protocol.DaemonCapabilityTaskSupplementV1
}

// mmxClaimOrchestratorWakeSupplement claims a pending wake supplement delivery
// for non-issue, non-chat Orchestrator tasks using the standard daemon wire shape.
func (h *Handler) mmxClaimOrchestratorWakeSupplement(w http.ResponseWriter, r *http.Request, task db.AgentTaskQueue) bool {
	if !h.mmxOrchestratorWakeEnabled(r.Context()) {
		return false
	}
	delivery, err := service.ClaimNextWakeSupplementDelivery(r.Context(), h.TxStarter, task.ID)
	if err != nil {
		slog.Warn("claim orchestrator wake supplement failed", "task_id", uuidToString(task.ID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to claim wake supplement")
		return true
	}
	if delivery == nil {
		return false
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"comment_id":  uuidToString(delivery.ID),
		"author_type": "agent",
		"author_name": "Orchestrator Wake Batch",
		"mode":        "steer",
		"content":     delivery.PayloadText,
		"created_at":  delivery.CreatedAt.UTC().Format(time.RFC3339),
	})
	return true
}

// mmxAckOrchestratorWakeSupplement acks a wake supplement delivery.
func (h *Handler) mmxAckOrchestratorWakeSupplement(w http.ResponseWriter, r *http.Request, task db.AgentTaskQueue, deliveryID pgtype.UUID, delivered bool, reason string) bool {
	if !h.mmxOrchestratorWakeEnabled(r.Context()) {
		return false
	}
	ok, err := service.AckWakeSupplementDelivery(r.Context(), h.TxStarter, task.ID, deliveryID, delivered, reason)
	if err != nil {
		slog.Warn("ack orchestrator wake supplement failed", "task_id", uuidToString(task.ID), "error", err)
		writeError(w, http.StatusInternalServerError, "failed to acknowledge wake supplement")
		return true
	}
	if !ok {
		return false
	}
	status := "delivered"
	if !delivered {
		status = "failed"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"comment_id": uuidToString(deliveryID),
		"status":     status,
	})
	return true
}

// mmxOnTaskEnded handles terminal wake-delivery settlement and autopilot session state upsert.
func (h *Handler) mmxOnTaskEnded(ctx context.Context, task db.AgentTaskQueue, workspaceID, status, failureReason string) {
	wsUUID, err := parseUUIDStrict(workspaceID)
	if err != nil {
		return
	}
	// Terminal-race recovery for un-acked wake supplement deliveries.
	if h.mmxOrchestratorWakeEnabled(ctx) && !task.IssueID.Valid && !task.ChatSessionID.Valid {
		if h.isOrchestratorAutopilotOrWakeTask(ctx, &task, wsUUID) {
			orchID, _ := service.ResolveOrchestratorAgentID(ctx, h.DB, wsUUID)
			created, err := service.SettleWakeDeliveriesOnTaskEnd(ctx, h.TxStarter, wsUUID, task.ID, orchID, task.OriginatorUserID, status == "completed")
			if err != nil {
				slog.Warn("settle wake deliveries on task end failed", "task_id", uuidToString(task.ID), "error", err)
			} else if created != nil && h.TaskService != nil {
				h.TaskService.NotifyTaskEnqueued(ctx, *created)
			}
		}
	}
	// Autopilot session state upsert.
	if h.mmxSessionPolicyEnabled(ctx) && !task.IssueID.Valid && !task.ChatSessionID.Valid &&
		(task.AutopilotRunID.Valid || service.IsOrchestratorWakeTask(task.Context)) {
		var apUUID pgtype.UUID
		if task.AutopilotRunID.Valid {
			if run, err := h.Queries.GetAutopilotRun(ctx, task.AutopilotRunID); err == nil {
				apUUID = run.AutopilotID
			}
		}
		override, _ := service.GetAutopilotSessionOverride(ctx, h.DB, apUUID)
		key := service.ResolveAutopilotSessionKey(apUUID, service.IsOrchestratorWakeTask(task.Context), override)
		if key != "" {
			ctxTokens, model := priorRunTelemetry(task.Result, task.ModelOverride)
			fp, _ := service.ComputeAutopilotPromptFingerprint(ctx, h.DB, apUUID, task.AgentID)
			if model == "" {
				model = sessionpolicy.CanonicalModelID(task.ModelOverride.String)
			}
			_ = service.RecordAutopilotSessionOutcome(ctx, h.DB, service.AutopilotSessionState{
				WorkspaceID:       wsUUID,
				AgentID:           task.AgentID,
				SessionKey:        key,
				SessionID:         task.SessionID.String,
				RuntimeID:         task.RuntimeID,
				WorkDir:           task.WorkDir.String,
				PriorModel:        model,
				LastContextTokens: ctxTokens,
				LastEndedAt:       time.Now().UTC(),
				LastTaskID:        task.ID,
				LastStatus:        status,
				LastFailureReason: failureReason,
				PromptFingerprint: fp,
			})
		}
	}
}
