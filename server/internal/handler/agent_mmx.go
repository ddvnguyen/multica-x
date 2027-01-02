package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/logger"

	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// TaskMachineStatusData is the scoped host/lane machine status delivered at
// claim time (M-832): only this task's own runtime/host plus active
// workspace-level alerts. No full-fleet dump.
type TaskMachineStatusData struct {
	RuntimeID     string                   `json:"runtime_id,omitempty"`
	Name          string                   `json:"name,omitempty"`
	Status        string                   `json:"status,omitempty"`
	LastSeenAt    string                   `json:"last_seen_at,omitempty"`
	DiskFreeGB    *float64                 `json:"disk_free_gb,omitempty"`
	DiskUsedPct   *float64                 `json:"disk_used_pct,omitempty"`
	DiskMount     string                   `json:"disk_mount,omitempty"`
	Load1         *float64                 `json:"load1,omitempty"`
	MemAvailGB    *float64                 `json:"mem_avail_gb,omitempty"`
	ServerVersion string                   `json:"server_version,omitempty"`
	ServerCommit  string                   `json:"server_commit,omitempty"`
	Issues        []TaskMachineStatusIssue `json:"issues,omitempty"`
}

// TaskMachineStatusIssue is one active workspace-level alert.
type TaskMachineStatusIssue struct {
	Kind       string   `json:"kind"`
	RuntimeID  string   `json:"runtime_id,omitempty"`
	DaemonID   string   `json:"daemon_id,omitempty"`
	DiskMount  string   `json:"disk_mount,omitempty"`
	DiskFreeGB *float64 `json:"disk_free_gb,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// TaskDecisionRecordData is the current Owner-authored decision context for
// an issue task. It mirrors the CLI's current decision read response.
type TaskDecisionRecordData struct {
	ID         string `json:"id"`
	Problem    string `json:"problem"`
	Decided    string `json:"decided"`
	Rationale  string `json:"rationale"`
	Scope      string `json:"scope"`
	OwnerQuote string `json:"owner_quote,omitempty"`
}

// TaskClaimFence explains why a queued run has not been claimed (M-769).
//
// ClaimAgentTask serializes per (issue, agent): a queued task stays unclaimable
// while another task of the same agent on the same issue is
// dispatched/running/waiting_local_directory. Without this, a blocked queue is
// indistinguishable from a scheduler miss — the M-767 symptom was a queued run
// with "free" role-route slots and nothing naming the run in front of it.
//
// Present only on queued runs that are actually fenced; absence means no
// sibling run is blocking (the claim just has not been attempted yet, or the
// block is a different fence such as capacity or runtime liveness).
// Advisory display metadata: it never gates a claim.
type TaskClaimFence struct {
	BlockedByRunID string `json:"blocked_by_run_id"`
	// BlockedByStatus is the blocking run's status, so a reader can tell a
	// normally-working run from one that has been sitting in dispatched.
	BlockedByStatus string `json:"blocked_by_status"`
	// QueuedForSeconds is how long the run has been queued when the response
	// is built, so a caller does not have to subtract created_at itself.
	QueuedForSeconds int64 `json:"queued_for_seconds"`
}

// FailoverHop is one superseded attempt of an auto-tier failover chain
// (M-919): which run, on which tier member, and why it was left behind. It
// mirrors service.failoverChainHop on the wire.
type FailoverHop struct {
	TaskID    string `json:"task_id,omitempty"`
	TierID    string `json:"tier_id,omitempty"`
	TierName  string `json:"tier_name,omitempty"`
	RuntimeID string `json:"runtime_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Attempt   int    `json:"attempt,omitempty"`
}

// taskFailoverContext is the chain metadata stored in a task's prompt context.
type taskFailoverContext struct {
	RootTaskID   string        `json:"failover_root_task_id"`
	OfTaskID     string        `json:"failover_of_task_id"`
	SupersededBy string        `json:"failover_superseded_by_task_id"`
	Attempt      int           `json:"failover_attempt"`
	From         *FailoverHop  `json:"failover_from"`
	History      []FailoverHop `json:"failover_history"`
}

// tierNameIndex maps a workspace tier catalog to id -> name for the batch
// hydration of AgentTaskResponse.TierName (M-660). Kept separate so the
// mapping is testable without a database.
func tierNameIndex(tiers []db.ModelTier) map[string]string {
	names := make(map[string]string, len(tiers))
	for _, tier := range tiers {
		names[uuidToString(tier.ID)] = tier.Name
	}
	return names
}

// hydrateTaskTierNames fills TierName on a page of run responses from the
// workspace tier catalog. One query per page, and none at all when no row
// carries a tier — list endpoints must never query per row (M-660).
func (h *Handler) hydrateTaskTierNames(ctx context.Context, workspaceID string, resp []AgentTaskResponse) {
	needed := false
	for _, row := range resp {
		if row.TierID != "" {
			needed = true
			break
		}
	}
	if !needed || workspaceID == "" {
		return
	}
	tiers, err := h.Queries.ListModelTiers(ctx, parseUUID(workspaceID))
	if err != nil {
		// A missing name is cosmetic: the UI falls back to the cached tier,
		// the model override, or the id prefix. Never fail the run list.
		slog.Warn("hydrate task tier names failed", "workspace_id", workspaceID, "error", err)
		return
	}
	names := tierNameIndex(tiers)
	for i := range resp {
		if resp[i].TierID != "" {
			resp[i].TierName = names[resp[i].TierID]
		}
	}
}

// tierIDsByAgent batch-loads tier selections for a list of agents in one
// query per agent (the join is tiny; N+1 is bounded by page size and matches
// the existing invocation-targets pattern for small lists).
func (h *Handler) tierIDsByAgent(ctx context.Context, agentIDs []pgtype.UUID) map[string][]string {
	out := make(map[string][]string, len(agentIDs))
	for _, aid := range agentIDs {
		ids, err := h.Queries.ListAgentTierIDs(ctx, aid)
		if err != nil {
			continue
		}
		strs := make([]string, 0, len(ids))
		for _, tid := range ids {
			strs = append(strs, uuidToString(tid))
		}
		out[uuidToString(aid)] = strs
	}
	return out
}

// enrichAgentResponseWithTiers fills resp.TierIDs from the agent_tier join
// (M-351). Deleted tiers simply stop appearing in ListAgentTiers, so the UI
// can render a still-selected-but-gone id as "unavailable".
func (h *Handler) enrichAgentResponseWithTiers(ctx context.Context, resp *AgentResponse, agentID pgtype.UUID) error {
	resp.NeedsSetup = h.mmxAgentNeedsSetup(ctx, agentID)
	ids, err := h.Queries.ListAgentTierIDs(ctx, agentID)
	if err != nil {
		return err
	}
	resp.TierIDs = make([]string, 0, len(ids))
	for _, tid := range ids {
		resp.TierIDs = append(resp.TierIDs, uuidToString(tid))
	}
	return nil
}

func mmxCreateAgentSubtype(w http.ResponseWriter, raw string) (string, bool) {
	subtype := raw
	if subtype == "" {
		subtype = "agent"
	}
	if subtype != "agent" && subtype != "role" && subtype != "external" {
		writeError(w, http.StatusBadRequest, "subtype must be agent, role, or external")
		return "", false
	}
	return subtype, true
}

// mmxPrepareCreateAgentRole gates the Role-only create fields and dispatches
// the model-free Role and external cloud identity create paths. It returns
// false when the request has been fully handled (created or errored) and the
// caller must return.
func (h *Handler) mmxPrepareCreateAgentRole(
	w http.ResponseWriter,
	r *http.Request,
	req CreateAgentRequest,
	rawFields map[string]json.RawMessage,
	subtype string,
	wsUUID pgtype.UUID,
	workspaceID, ownerID string,
	conversationStarters []AgentConversationStarter,
) (pgtype.UUID, bool) {
	// External cloud identities are not gated behind the Role feature flag.
	if subtype == "external" {
		h.createExternalAgent(w, r, req, rawFields, wsUUID, workspaceID, ownerID, conversationStarters)
		return pgtype.UUID{}, false
	}
	// The Role subtype and its fields only exist behind the workspace flag.
	// Deny every request that tries to use them while the flag is off rather
	// than silently dropping the fields.
	if hasField(rawFields, "subtype") || hasField(rawFields, "tier_role") || hasField(rawFields, "implements_role_id") {
		if !featureflags.AgentRoleTypeEnabledForWorkspace(r.Context(), h.FeatureFlags, workspaceID) {
			writeError(w, http.StatusForbidden, "agent role type is not enabled for this workspace")
			return pgtype.UUID{}, false
		}
	}
	if subtype == "role" {
		h.createRoleAgent(w, r, req, rawFields, wsUUID, workspaceID, ownerID, conversationStarters)
		return pgtype.UUID{}, false
	}
	// A model-free Role has no implements_role link, and tier_role is a
	// Role-only setting enforced by the database CHECK as well.
	if req.TierRole != "" {
		writeError(w, http.StatusBadRequest, "tier_role is only valid on a Role")
		return pgtype.UUID{}, false
	}
	var implementsRoleID pgtype.UUID
	if req.ImplementsRoleID != "" {
		if !h.requireRoleManager(w, r, workspaceID) {
			return pgtype.UUID{}, false
		}
		var ok bool
		implementsRoleID, ok = h.resolveImplementableRole(w, r, workspaceID, ownerID, req.ImplementsRoleID)
		if !ok {
			return pgtype.UUID{}, false
		}
	}
	return implementsRoleID, true
}

type mmxAgentRoleUpdate struct {
	targetSubtype             string
	subtypeChange             bool
	tierRoleValue             string
	implementsRoleValue       string
	shouldClearImplementsRole bool
	shouldClearTierRole       bool
}

func (h *Handler) mmxParseAgentRoleUpdate(
	w http.ResponseWriter,
	r *http.Request,
	existing db.Agent,
	req UpdateAgentRequest,
	rawFields map[string]json.RawMessage,
) (mmxAgentRoleUpdate, bool) {
	var out mmxAgentRoleUpdate
	// External cloud identities have an immutable subtype and reject runtime,
	// model, tier, role, and secret-config fields (M-1384 / M-1378 S2).
	if existing.Subtype == "external" {
		out.targetSubtype = "external"
		if !validateExternalAgentUpdate(w, req, rawFields) {
			return out, false
		}
		return out, true
	}
	if req.Subtype != nil && *req.Subtype == "external" {
		writeError(w, http.StatusBadRequest, "cannot convert an existing agent or role to external")
		return out, false
	}
	// Role subtype fields are gated by the workspace flag. Deny their use
	// while it is off instead of silently ignoring a requested link or tier.
	if hasField(rawFields, "subtype") || hasField(rawFields, "implements_role_id") || hasField(rawFields, "tier_role") {
		if !featureflags.AgentRoleTypeEnabledForWorkspace(r.Context(), h.FeatureFlags, uuidToString(existing.WorkspaceID)) {
			writeError(w, http.StatusForbidden, "agent role type is not enabled for this workspace")
			return out, false
		}
	}
	// M-567: subtype is now a guarded conversion rather than an immutable
	// field. Validate the target value here; the stateful guards (live tasks
	// and Role dependents) run inside the update transaction below so nothing
	// can enqueue between the check and the write. A same-type value is an
	// accepted no-op.
	out.targetSubtype = existing.Subtype
	if req.Subtype != nil {
		if *req.Subtype != "agent" && *req.Subtype != "role" {
			writeError(w, http.StatusBadRequest, "subtype must be agent or role")
			return out, false
		}
		out.targetSubtype = *req.Subtype
		out.subtypeChange = out.targetSubtype != existing.Subtype
	}
	// Tri-state handling keys off raw field presence: a JSON null decodes to
	// a nil pointer but still means "clear the column".
	if hasField(rawFields, "tier_role") {
		if out.targetSubtype != "role" {
			writeError(w, http.StatusBadRequest, "tier_role is only valid on a Role")
			return out, false
		}
		if isExplicitClear(rawFields, "tier_role") {
			out.shouldClearTierRole = true
		} else if req.TierRole == nil {
			writeError(w, http.StatusBadRequest, "tier_role must be a string or null")
			return out, false
		} else if err := validateAgentTierRole(*req.TierRole); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return out, false
		} else {
			out.tierRoleValue = *req.TierRole
		}
	}
	if hasField(rawFields, "implements_role_id") {
		if isExplicitClear(rawFields, "implements_role_id") {
			out.shouldClearImplementsRole = true
		} else {
			// The target subtype matters here: a Role cannot implement a
			// Role, but a Role converting back to an Agent may link one.
			if out.targetSubtype == "role" {
				writeError(w, http.StatusBadRequest, "a Role cannot implement another Role")
				return out, false
			}
			if req.ImplementsRoleID == nil {
				writeError(w, http.StatusBadRequest, "implements_role_id must be a Role id or null")
				return out, false
			}
			if !h.requireRoleManager(w, r, uuidToString(existing.WorkspaceID)) {
				return out, false
			}
			out.implementsRoleValue = *req.ImplementsRoleID
		}
	}
	return out, true
}

func (h *Handler) mmxApplyAgentRoleUpdateParams(
	w http.ResponseWriter,
	r *http.Request,
	existing db.Agent,
	req UpdateAgentRequest,
	update mmxAgentRoleUpdate,
	params *db.UpdateAgentParams,
) bool {
	if req.AllowHumanTriggeredAdmin != nil {
		params.AllowHumanTriggeredAdmin = pgtype.Bool{Bool: *req.AllowHumanTriggeredAdmin, Valid: true}
	}
	if req.AllowCrossWorkspace != nil {
		params.AllowCrossWorkspace = pgtype.Bool{Bool: *req.AllowCrossWorkspace, Valid: true}
	}
	if update.tierRoleValue != "" {
		params.TierRole = pgtype.Text{String: update.tierRoleValue, Valid: true}
	}
	if update.implementsRoleValue != "" {
		roleUUID, ok := h.resolveImplementableRole(w, r, uuidToString(existing.WorkspaceID), requestUserID(r), update.implementsRoleValue)
		if !ok {
			return false
		}
		params.ImplementsRoleID = roleUUID
	}
	if req.Subtype != nil {
		params.Subtype = pgtype.Text{String: *req.Subtype, Valid: true}
	}
	return true
}

func (h *Handler) mmxResolveUpdateAccountSelection(
	w http.ResponseWriter,
	r *http.Request,
	existing db.Agent,
	req UpdateAgentRequest,
	targetRuntimeID pgtype.UUID,
	params *db.UpdateAgentParams,
) (bool, agentAccountSelection, bool) {
	// Account selection (M-153). Mode and id are applied together after the
	// main update (SetAgentAccount), so the consistency CHECK never sees half.
	accountChanged := req.AccountMode != nil || req.AccountID != nil
	var accountSel agentAccountSelection
	if accountChanged {
		modeVal, idVal := "", ""
		if req.AccountMode != nil {
			modeVal = *req.AccountMode
		}
		if req.AccountID != nil {
			idVal = *req.AccountID
		}
		var selErr error
		accountSel, selErr = normalizeAccountSelection(
			req.AccountMode != nil, modeVal, req.AccountID != nil, idVal,
			existing.AccountMode, existing.AccountID,
		)
		if selErr != nil {
			writeError(w, http.StatusBadRequest, selErr.Error())
			return false, accountSel, false
		}
	} else {
		accountSel = agentAccountSelection{Mode: existing.AccountMode, ID: existing.AccountID}
	}
	// A runtime change must not leave a non-default account on a runtime that
	// cannot honour it, so validate whenever either side moved.
	if accountChanged || req.RuntimeID != nil {
		targetRuntime, rtErr := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{
			ID: targetRuntimeID, WorkspaceID: existing.WorkspaceID,
		})
		if rtErr != nil {
			writeError(w, http.StatusBadRequest, "invalid runtime_id")
			return false, accountSel, false
		}
		if status, msg := h.validateAgentAccount(r.Context(), existing.WorkspaceID, targetRuntime, accountSel); status != 0 {
			writeError(w, status, msg)
			return false, accountSel, false
		}
	}

	// Freebuff account pick in runtime_config (M-165). Validated against the
	// runtime that will be in force after this update; moving an agent to a
	// runtime that cannot honour the pick strips it from the stored config,
	// the same reset rule the freebuff-desktop account columns follow.
	freebuffPickRC := existing.RuntimeConfig
	if params.RuntimeConfig != nil {
		freebuffPickRC = params.RuntimeConfig
	}
	if pick := freebuffAccountPickFromRuntimeConfig(freebuffPickRC); pick.HasPick {
		effRuntime, rtErr := h.Queries.GetAgentRuntimeForWorkspace(r.Context(), db.GetAgentRuntimeForWorkspaceParams{
			ID: targetRuntimeID, WorkspaceID: existing.WorkspaceID,
		})
		if rtErr != nil {
			writeError(w, http.StatusBadRequest, "invalid runtime_id")
			return false, accountSel, false
		}
		if status, msg := validateFreebuffAccountPick(effRuntime, freebuffPickRC); status != 0 {
			writeError(w, status, msg)
			return false, accountSel, false
		}
		if effRuntime.Provider != FreebuffProvider {
			if stripped, changed := stripFreebuffAccountPick(freebuffPickRC); changed {
				params.RuntimeConfig = stripped
			}
		}
	}
	return accountChanged, accountSel, true
}

func mmxApplyTaskToResponseExtras(resp *AgentTaskResponse, t db.AgentTaskQueue) {
	modelOverride := ""
	// The run's stamped model. UI surfaces use it as the suffix when a
	// run carries no tier (or its tier was deleted); the daemon claim
	// path overwrites it with the OpenClaw fallback when unstamped.
	if t.ModelOverride.Valid {
		modelOverride = t.ModelOverride.String
	}
	sessionID := ""
	if t.SessionID.Valid {
		sessionID = t.SessionID.String
	}
	var failover taskFailoverContext
	_ = json.Unmarshal(t.Context, &failover)
	failoverMaxAttempts := 0
	if failover.Attempt > 0 {
		failoverMaxAttempts = service.TierFailoverMaxAttempts()
	}
	triggerEvidenceKind := ""
	if t.TriggerEvidenceKind.Valid {
		triggerEvidenceKind = t.TriggerEvidenceKind.String
	}
	resp.TriggerEvidenceKind = triggerEvidenceKind
	resp.WasCorrected = service.WasCorrectedTask(t)
	resp.ReconciliationNote = service.ReconciliationNoteTask(t)
	resp.SessionID = sessionID
	// M-359 run record: which tier stamped this run, whether the sender
	// pinned it (explicit) or the resolver picked it (auto), and whether
	// it is parked waiting on that tier's capacity. TierName is filled by
	// the list handlers in one batch query (M-660); the single-row claim
	// paths leave it empty because they do not render a name.
	resp.TierID = uuidToString(t.TierID)
	resp.TierMemberID = uuidToString(t.TierMemberID)
	resp.TierExplicit = t.TierExplicit
	resp.TierParked = t.TierParked
	resp.ModelOverride = modelOverride
	resp.TierQualityFallback = t.TierQualityFallback
	resp.TierQualityUnverified = t.TierQualityUnverified
	resp.FailoverRootTaskID = failover.RootTaskID
	resp.FailoverOfTaskID = failover.OfTaskID
	resp.FailoverSupersededByTaskID = failover.SupersededBy
	resp.FailoverAttempt = failover.Attempt
	resp.FailoverMaxAttempts = failoverMaxAttempts
	resp.FailoverFrom = failover.From
	resp.FailoverHistory = failover.History
}

func (h *Handler) mmxApplySubtypeChange(
	w http.ResponseWriter,
	r *http.Request,
	q *db.Queries,
	existing db.Agent,
	targetSubtype, actorType, actorID, id string,
) bool {
	// the active-task count below cannot go stale before the write.
	// FOR UPDATE conflicts with the enqueue path's FOR KEY SHARE, so
	// the active-task count below cannot go stale before the write.
	locked, err := q.GetAgentForUpdate(r.Context(), existing.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to lock agent")
		return false
	}
	if locked.Subtype != existing.Subtype {
		writeError(w, http.StatusConflict, "the agent type changed while this request was in flight; retry")
		return false
	}
	activeTasks, err := q.CountActiveTasksForAgent(r.Context(), existing.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to count active agent tasks")
		return false
	}
	if activeTasks > 0 {
		writeError(w, http.StatusConflict, "wait for runs to finish before changing the agent type")
		return false
	}
	if targetSubtype == "agent" {
		dependents, err := q.ListAgentsImplementingRole(r.Context(), db.ListAgentsImplementingRoleParams{
			RoleID:         existing.ID,
			ExcludeAgentID: existing.ID,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load Role dependents")
			return false
		}
		if len(dependents) > 0 {
			names := make([]string, 0, len(dependents))
			for _, dependent := range dependents {
				names = append(names, dependent.Name)
			}
			writeError(w, http.StatusConflict, fmt.Sprintf("%d agents implement this Role; unlink them first: %s", len(dependents), strings.Join(names, ", ")))
			return false
		}
	} else if locked.ImplementsRoleID.Valid {
		// The new Role cannot itself implement a Role. Clear the link
		// inside the transaction: the agent_implements_role_check
		// constraint is evaluated by the UPDATE below, so a post-commit
		// clear would be too late. The UI's confirm text spells this
		// out before the user submits.
		if _, err := q.ClearAgentImplementsRole(r.Context(), existing.ID); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to clear the Role link")
			return false
		}
	}
	// Exactly one activity row per conversion, in the same tx.
	details, _ := json.Marshal(map[string]any{
		"agent_id":     uuidToString(existing.ID),
		"agent_name":   existing.Name,
		"from_subtype": existing.Subtype,
		"to_subtype":   targetSubtype,
	})
	if _, err := q.CreateActivity(r.Context(), db.CreateActivityParams{
		ID:          dbid.NewV7(),
		WorkspaceID: existing.WorkspaceID,
		IssueID:     pgtype.UUID{}, // agent type changes are not tied to an issue
		ActorType:   pgtype.Text{String: actorType, Valid: true},
		ActorID:     parseUUID(actorID),
		Action:      "agent_type_changed",
		Details:     details,
	}); err != nil {
		slog.Warn("agent type change activity write failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
		writeError(w, http.StatusInternalServerError, "failed to record agent type change")
		return false
	}
	return true
}

func (h *Handler) mmxResolveCreateAgentAccount(
	w http.ResponseWriter,
	r *http.Request,
	wsUUID pgtype.UUID,
	runtime db.AgentRuntime,
	req CreateAgentRequest,
	rc []byte,
) (agentAccountSelection, bool) {
	// Account selection (M-153).
	accountSel, err := normalizeAccountSelection(true, req.AccountMode, true, req.AccountID, accountModeDefault, pgtype.UUID{})
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return accountSel, false
	}
	if status, msg := h.validateAgentAccount(r.Context(), wsUUID, runtime, accountSel); status != 0 {
		writeError(w, status, msg)
		return accountSel, false
	}
	// Freebuff account pick in runtime_config (M-165). Validated against the
	// runtime the agent is being created on.
	if status, msg := validateFreebuffAccountPick(runtime, rc); status != 0 {
		writeError(w, status, msg)
		return accountSel, false
	}
	return accountSel, true
}

func (h *Handler) mmxPersistAgentTierSelection(
	w http.ResponseWriter,
	r *http.Request,
	agentID pgtype.UUID,
	id string,
	validatedTierIDs []pgtype.UUID,
	tierIDs *[]string,
) bool {
	// M-351: persist the tier selection after the row update. Delete-then-
	// insert keeps partial writes impossible without a tx, and every id was
	// validated against this workspace above.
	if tierIDs == nil {
		return true
	}
	if _, err := h.Queries.SetAgentTiers(r.Context(), agentID); err != nil {
		slog.Warn("update agent: set tier selection failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
		writeError(w, http.StatusInternalServerError, "failed to update agent tier selection")
		return false
	}
	for _, tu := range validatedTierIDs {
		if _, err := h.Queries.AddAgentTier(r.Context(), db.AddAgentTierParams{
			AgentID: agentID, TierID: tu,
		}); err != nil {
			slog.Warn("update agent: add tier selection failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
			writeError(w, http.StatusInternalServerError, "failed to update agent tier selection")
			return false
		}
	}
	return true
}

func (h *Handler) mmxClearAgentRoleFields(
	w http.ResponseWriter,
	r *http.Request,
	updated db.Agent,
	id string,
	update mmxAgentRoleUpdate,
) (db.Agent, bool) {
	var err error
	if update.shouldClearImplementsRole {
		updated, err = h.Queries.ClearAgentImplementsRole(r.Context(), updated.ID)
		if err != nil {
			slog.Warn("clear agent implements_role_id failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
			writeError(w, http.StatusInternalServerError, "failed to clear implements_role_id")
			return updated, false
		}
	}
	if update.shouldClearTierRole {
		updated, err = h.Queries.ClearAgentTierRole(r.Context(), updated.ID)
		if err != nil {
			slog.Warn("clear agent tier_role failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
			writeError(w, http.StatusInternalServerError, "failed to clear tier_role")
			return updated, false
		}
	}
	return updated, true
}

func (h *Handler) mmxApplyAgentAccount(
	w http.ResponseWriter,
	r *http.Request,
	updated db.Agent,
	id string,
	accountChanged bool,
	accountSel agentAccountSelection,
) (db.Agent, bool) {
	if !accountChanged {
		return updated, true
	}
	updated, err := h.Queries.SetAgentAccount(r.Context(), db.SetAgentAccountParams{
		ID:          updated.ID,
		AccountMode: accountSel.Mode,
		AccountID:   accountSel.ID,
	})
	if err != nil {
		slog.Warn("set agent account failed", append(logger.RequestAttrs(r), "error", err, "agent_id", id)...)
		writeError(w, http.StatusInternalServerError, "failed to update agent account")
		return updated, false
	}
	return updated, true
}
