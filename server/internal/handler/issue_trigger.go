package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issueworkflow"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// maxPreviewTriggerIssues caps a single preview request so a pathological
// selection cannot fan out into thousands of readiness probes.
const maxPreviewTriggerIssues = 500

// issueRoleRequester names the human a Role pick on this write is authorized
// against (M-597): a member acts as themselves, an agent or system principal as
// the human originator resolved from its task — the same principal the write
// boundary's invoke gate already used. Zero when none resolves, which admits
// only a public_to workspace Role, exactly as the enqueue would (M-1247).
func (h *Handler) issueRoleRequester(r *http.Request, actorType, actorID string) pgtype.UUID {
	userID := actorID
	if actorType != "member" {
		userID = h.invokeOriginatorFromRequest(r, actorType, actorID)
	}
	uid, err := util.ParseUUID(userID)
	if err != nil {
		return pgtype.UUID{}
	}
	return uid
}

// issueTriggerWriteProbe builds the probe the write paths feed to
// WillEnqueueRun. It enforces the same canInvokeAgent gate as preview and
// validateAssigneePair so promoting an issue out of backlog cannot start a
// private or restricted agent the caller is not allowed to invoke. The
// self-loop check needs the request's X-Task-ID header.
func (h *Handler) issueTriggerWriteProbe(r *http.Request, actorType, actorID, workspaceID string, issue db.Issue) service.IssueTriggerProbe {
	originatorUserID := h.invokeOriginatorFromRequest(r, actorType, actorID)
	return service.IssueTriggerProbe{
		CanAccessAgent: func(agent db.Agent) bool {
			return h.canInvokeAgent(r.Context(), agent, actorType, actorID, originatorUserID, workspaceID)
		},
		RoleRequester: h.issueRoleRequester(r, actorType, actorID),
		IsSelfLoop: func(targetAgentID pgtype.UUID) bool {
			return h.isAgentRunningOnIssue(r, actorType, issue, targetAgentID)
		},
		SuppressActiveSelfAssignment: func(agentID pgtype.UUID) bool {
			suppress := h.shouldSuppressActiveSelfAssignment(r.Context(), actorType, actorID, issue.ID, agentID)
			if suppress {
				slog.Info("suppressing duplicate self-assignment enqueue",
					"issue_id", uuidToString(issue.ID),
					"agent_id", uuidToString(agentID),
				)
			}
			return suppress
		},
	}
}

// issueTriggerPreviewProbe mirrors the real write-time gates for the read-only
// preview: the private-agent gate (so preview never leaks a private agent's
// readiness to a member who cannot see it — matching validateAssigneePair /
// canEnqueueSquadLeader) and the same self-loop guard.
func (h *Handler) issueTriggerPreviewProbe(r *http.Request, actorType, actorID, workspaceID string, issue db.Issue) service.IssueTriggerProbe {
	originatorUserID := h.invokeOriginatorFromRequest(r, actorType, actorID)
	return service.IssueTriggerProbe{
		RoleRequester: h.issueRoleRequester(r, actorType, actorID),
		CanAccessAgent: func(agent db.Agent) bool {
			return h.canInvokeAgent(r.Context(), agent, actorType, actorID, originatorUserID, workspaceID)
		},
		IsSelfLoop: func(targetAgentID pgtype.UUID) bool {
			return h.isAgentRunningOnIssue(r, actorType, issue, targetAgentID)
		},
		SuppressActiveSelfAssignment: func(agentID pgtype.UUID) bool {
			return h.shouldSuppressActiveSelfAssignment(r.Context(), actorType, actorID, issue.ID, agentID)
		},
	}
}

// shouldSuppressActiveSelfAssignment prevents a trusted task-scoped agent
// actor from creating another run for the target pair merely to claim issue
// ownership. It intentionally checks the TARGET pair, not whether the actor is
// busy anywhere: cross-issue self handoffs are a supported workflow and must
// still enqueue when the target has no active run. Query errors fail closed
// against the external enqueue side effect while leaving the ownership write
// itself intact. The API still returns success for that ownership write; only
// the server log exposes the failed advisory lookup, because enqueue is the
// optional side effect and suppressing it is safer than risking duplicate work.
func (h *Handler) shouldSuppressActiveSelfAssignment(ctx context.Context, actorType, actorID string, issueID, targetAgentID pgtype.UUID) bool {
	if actorType != "agent" || actorID == "" || actorID != uuidToString(targetAgentID) {
		return false
	}
	active, err := h.Queries.HasActiveTaskForIssueAndAgent(ctx, db.HasActiveTaskForIssueAndAgentParams{IssueID: issueID, AgentID: targetAgentID})
	return active || err != nil
}

// logDeclinedIssueRun records why an issue write that could have started a run
// did not (#10845). The precise cause goes to server logs, not the write
// response (see admission.go). Parking an assignment in backlog is routine, so
// it logs at debug.
func logDeclinedIssueRun(ctx context.Context, issue db.Issue, trigger service.IssueRunTrigger) {
	if trigger.DeclineReason == "" {
		return
	}
	level := slog.LevelInfo
	if trigger.DeclineReason == ReasonDeferred {
		level = slog.LevelDebug
	}
	slog.Log(ctx, level, "issue write did not start a run",
		"issue_id", uuidToString(issue.ID),
		"assignee_type", issue.AssigneeType.String,
		"assignee_id", uuidToString(issue.AssigneeID),
		"reason", trigger.DeclineReason,
	)
}

// IssueRunOutcome tells the caller of an issue write what happened to the run
// it could have started (#10845). It has the shape of CommentTriggerOutcome:
// target_id is the assignee the issue names (the squad id for a squad) and
// reason_code a stable dispatch code. Like trigger_outcomes it goes to the
// caller only, never into the issue:updated broadcast.
type IssueRunOutcome struct {
	TargetType string             `json:"target_type"` // "agent" | "squad"
	TargetID   string             `json:"target_id"`
	Status     DispatchStatus     `json:"status"` // queued | coalesced | deferred | blocked
	ReasonCode DispatchReasonCode `json:"reason_code"`
}

// resolveIssueRun starts the run an issue write decided on and reports the
// result. willRun is the predicate's decision before suppress_run; a write
// that could not have started a run (no reason either) reports nothing.
//
// When the caller cannot invoke the assigned agent (for example, promoting a
// backlog issue assigned to someone else's private agent), the write probe
// declines the run. The caller then gets invocation_not_allowed whatever the
// underlying cause, so the response never reveals the agent's readiness, and
// the issue gets a system notice so the status change is not read as a run
// that silently failed to start.
func (h *Handler) resolveIssueRun(r *http.Request, issue db.Issue, trigger service.IssueRunTrigger, willRun, suppressRun bool, actorType, actorID, workspaceID, handoffNote string, override service.TierTriggerOverride) *IssueRunOutcome {
	if issue.AssigneeType.String != "agent" && issue.AssigneeType.String != "squad" {
		return nil
	}
	var status DispatchStatus
	var reason DispatchReasonCode
	switch {
	case willRun && suppressRun:
		status, reason = DispatchDeferred, ReasonRunSuppressed
		// Otherwise the dependency rule starts on its next pass the run this
		// write declined.
		if err := h.Queries.DismissIssueBlockerRelease(r.Context(), issue.ID); err != nil {
			slog.Warn("dismiss blocker release failed", "issue_id", uuidToString(issue.ID), "error", err)
		}
	case willRun:
		status, reason = h.dispatchIssueRun(r.Context(), issue, trigger, actorType, actorID, handoffNote, override, h.issueRoleRequester(r, actorType, actorID))
		if reason == ReasonInvocationNotAllowed {
			if err := h.Queries.DismissIssueBlockerRelease(r.Context(), issue.ID); err != nil {
				slog.Warn("dismiss blocker release failed", "issue_id", uuidToString(issue.ID), "error", err)
			}
		}
	case trigger.DeclineReason != "":
		status, reason = declinedRunStatus(trigger.DeclineReason), trigger.DeclineReason
		if trigger.DeclineReason == ReasonInvocationNotAllowed {
			if err := h.Queries.DismissIssueBlockerRelease(r.Context(), issue.ID); err != nil {
				slog.Warn("dismiss blocker release failed", "issue_id", uuidToString(issue.ID), "error", err)
			}
		}
	default:
		return nil
	}
	// The caller's own invocation right is the last word on the outcome: a
	// move by someone who may not invoke the assignee is blocked even when the
	// assignee itself is ready. The notice therefore follows this gate —
	// emitting it earlier leaves the promotion tests' denied notice missing
	// whenever only the caller (not the target) is the reason.
	if !h.callerCanInvokeIssueAssignee(r, issue, actorType, actorID, workspaceID) {
		status, reason = DispatchBlocked, ReasonInvocationNotAllowed
	}
	if reason == ReasonInvocationNotAllowed && !suppressRun {
		h.noteTriggerFailure(r.Context(), issue, issueRunInvocationDeniedNotice, pgtype.UUID{})
	}
	// A blocker decline is not a refusal the caller must repair — the
	// blockers_done system wakeup rearms the wait — but without a notice the
	// write reads as a run that silently failed to start (M-928).
	if reason == ReasonBlockedByIssue && !suppressRun {
		h.noteTriggerFailure(r.Context(), issue, issueRunBlockedByIssueNotice, pgtype.UUID{})
	}
	h.recordUpdateIssueAgentTokenActing(r.Context(), workspaceID, uuidToString(issue.ID), status)
	return &IssueRunOutcome{
		TargetType: issue.AssigneeType.String,
		TargetID:   uuidToString(issue.AssigneeID),
		Status:     status,
		ReasonCode: reason,
	}
}

// issueRunInvocationDeniedNotice names neither the mover nor the agent's access
// settings, so every member who can read the issue may see it.
const issueRunInvocationDeniedNotice = "This change did not start the assignee: whoever made it is not allowed to invoke it, and it will not start on its own when blockers finish. Someone allowed to invoke it can start it, for example by mentioning it in a comment."

// issueRunBlockedByIssueNotice explains a blocker decline: no run was queued,
// and none needs a manual repair — the blockers_done wait rearms and the run
// starts once the blockers finish.
const issueRunBlockedByIssueNotice = "This change did not start the assignee: the issue is waiting on open blockers. No action is needed — the run starts automatically once the blockers finish."

// declinedRunStatus maps a decline reason to its status, matching the comment
// path: a run already pending or active covers the write, backlog parks it,
// and anything else is blocked.
func declinedRunStatus(reason DispatchReasonCode) DispatchStatus {
	switch reason {
	case ReasonCoalesced:
		return DispatchCoalesced
	case ReasonDeferred, ReasonAlreadyActive:
		return DispatchDeferred
	}
	return DispatchBlocked
}

// callerCanInvokeIssueAssignee applies the preview probe's gate to the agent
// that runs: the assignee, or a squad's leader. A target that no longer
// resolves has no readiness to expose.
func (h *Handler) callerCanInvokeIssueAssignee(r *http.Request, issue db.Issue, actorType, actorID, workspaceID string) bool {
	agentID := issue.AssigneeID
	if issue.AssigneeType.String == "squad" {
		squad, err := h.Queries.GetSquadInWorkspace(r.Context(), db.GetSquadInWorkspaceParams{ID: issue.AssigneeID, WorkspaceID: issue.WorkspaceID})
		if err != nil {
			return true
		}
		agentID = squad.LeaderID
	}
	agent, err := h.Queries.GetAgent(r.Context(), agentID)
	if err != nil {
		return true
	}
	return h.invokeAgentDecision(r.Context(), h.Queries, agent, actorType, actorID, h.invokeOriginatorFromRequest(r, actorType, actorID), workspaceID)
}

// dispatchIssueRun executes the enqueue side effect for a decision produced by
// WillEnqueueRun and reports what happened. handoffNote is a legacy API input
// retained for installed clients and travels only with a run that actually
// starts. The squad path still flows through enqueueSquadLeaderTask so the
// leader access gate and pending dedup stay in one place.
func (h *Handler) dispatchIssueRun(ctx context.Context, issue db.Issue, trigger service.IssueRunTrigger, actorType, actorID, handoffNote string, override service.TierTriggerOverride, roleRequester pgtype.UUID) (DispatchStatus, DispatchReasonCode) {
	// A workflow step handoff is new work for the same agent even while its
	// previous run is active: never coalesce it into that run (M-989).
	if trigger.WorkflowHandoff {
		override.SkipEnqueueDedup = true
	}
	switch trigger.AssigneeType {
	case "agent":
		// M-1332: a member's manual assign/reassign releases the card's
		// circuit breaker counts and escalation marker for the target agent.
		if actorType == "member" && issue.AssigneeID.Valid {
			h.TaskService.ClearCardTierFailuresForAgent(ctx, issue, issue.AssigneeID)
		}
		// The member who performed this assign/promote is the accountable human
		// for the run (MUL-4302 §4). An agent actor is not a human, so only a
		// member actor is threaded; otherwise attribution falls back to the chain.
		if !override.IsZero() {
			return h.dispatchIssueRunWithTier(ctx, issue, trigger, actorType, actorID, handoffNote, override, roleRequester)
		}
		var err error
		if trigger.WorkflowHandoff {
			_, err = h.TaskService.EnqueueTaskForWorkflowHandoff(ctx, issue, handoffNote, roleRequester)
		} else {
			_, err = h.TaskService.EnqueueTaskForIssueWithHandoff(ctx, issue, handoffNote, roleRequester)
		}
		if err == nil {
			return DispatchQueued, ReasonQueued
		}
		// M-994: mention + assign coalescing. If this assign is performed by an
		// agent that recently mentioned the same agent on this issue, fold those
		// mentions into the new assignment task and drop the mention tasks.
		var mentionComments []string
		var actorTaskID pgtype.UUID
		if run, ok := middleware.TaskRunFromContext(ctx); ok && run.TaskID.Valid {
			mentionComments = h.recentMentionCommentIDs(ctx, uuidToString(issue.ID), uuidToString(issue.AssigneeID), uuidToString(run.TaskID))
			actorTaskID = run.TaskID
		}
		task, err := h.TaskService.EnqueueTaskForIssueWithTierHandoff(ctx, issue, handoffNote, roleRequester, trigger.WasCorrection, override)
		if err != nil {
			return issueEnqueueFailure(issue, issue.AssigneeID, err)
		}
		if len(mentionComments) > 0 {
			h.foldMentionCommentsIntoTask(ctx, task.ID, issue, issue.AssigneeID, mentionComments, actorTaskID)
		}
		return DispatchQueued, ReasonQueued
	case "squad":
		return h.enqueueSquadLeaderTask(ctx, issue, actorType, actorID, handoffNote, trigger.WorkflowHandoff, trigger.WasCorrection)
	}
	return DispatchBlocked, ReasonTargetUnavailable
}

// resolveIssueRunTierOverride parses M-359 explicit-pick fields from an
// assign write (tier_id, or runtime_id+model one-off). Empty = zero
// override, plain assign. A client-supplied tier pick is Role-only (M-647):
// agentID is the target and is validated against the Role's role-keyed list.
// A preset resolved from a retired agent id is server-derived, not a pick,
// and keeps the pre-M-647 behaviour via aliasPreset=true.
// Unknown tier or runtime → typed error the caller surfaces as a structured
// block (no silent fallback).
func (h *Handler) resolveIssueRunTierOverride(ctx context.Context, workspaceID, agentID pgtype.UUID, tierID, presetID, runtimeID, model string, requester pgtype.UUID, aliasPreset bool) (service.TierTriggerOverride, error) {
	if presetID != "" {
		presetUUID, err := util.ParseUUID(presetID)
		if err != nil || tierID != "" || runtimeID != "" || model != "" {
			return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
		}
		var enabled bool
		if err := h.DB.QueryRow(ctx, `SELECT settings @> '{"agent_presets_enabled":true}'::jsonb FROM workspace WHERE id = $1`, workspaceID).Scan(&enabled); err != nil || !enabled {
			return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
		}
		var presetAgentID, presetTierID pgtype.UUID
		if err := h.DB.QueryRow(ctx, `SELECT agent_id, tier_id FROM agent_preset WHERE id = $1 AND workspace_id = $2`, presetUUID, workspaceID).Scan(&presetAgentID, &presetTierID); err != nil {
			return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
		}
		if aliasPreset {
			// Retired-agent aliases are server-derived, not a pick. Keep the
			// pre-M-647 validation (including disabled-tier fallback) exactly.
			tier, err := h.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{ID: presetTierID, WorkspaceID: workspaceID})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
			}
			if err == nil && tier.Enabled && tier.ManualOnly && !h.isWorkspaceOwnerMember(ctx, workspaceID, requester) {
				return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
			}
		} else if presetTierID.Valid {
			presetAgent, aerr := h.Queries.GetAgent(ctx, presetAgentID)
			if aerr != nil {
				return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
			}
			if _, verr := h.TaskService.ValidateExplicitRoleTier(ctx, presetAgent, presetTierID, requester); verr != nil {
				return service.TierTriggerOverride{}, verr
			}
		}
		return service.TierTriggerOverride{TierID: presetTierID, PresetID: presetUUID, PresetAgentID: presetAgentID, Requester: requester}, nil
	}
	if tierID == "" && runtimeID == "" && model == "" {
		return service.TierTriggerOverride{}, nil
	}
	if tierID != "" {
		tierUUID, err := util.ParseUUID(tierID)
		if err != nil {
			return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
		}
		// M-647: a named tier is a Role-only pick. The shared guard checks the
		// Role flag, the Role's role-keyed list, enabled and manual-only, so a
		// plain Agent or a tier outside the Role is refused at the boundary —
		// before any task is enqueued.
		targetAgent, aerr := h.Queries.GetAgent(ctx, agentID)
		if aerr != nil {
			return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
		}
		if _, verr := h.TaskService.ValidateExplicitRoleTier(ctx, targetAgent, tierUUID, requester); verr != nil {
			return service.TierTriggerOverride{}, verr
		}
		return service.TierTriggerOverride{TierID: tierUUID, Requester: requester}, nil
	}
	runtimeUUID, err := util.ParseUUID(runtimeID)
	if err != nil {
		return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
	}
	if _, err := h.Queries.GetAgentRuntime(ctx, runtimeUUID); err != nil {
		return service.TierTriggerOverride{}, service.ErrExplicitTierUnavailable
	}
	return service.TierTriggerOverride{RuntimeID: runtimeUUID, Model: model, Requester: requester}, nil
}

// isWorkspaceOwnerMember reports whether userID holds the owner role in the
// workspace (handler-side twin of the service check; strict owner, no admin).
func (h *Handler) isWorkspaceOwnerMember(ctx context.Context, workspaceID, userID pgtype.UUID) bool {
	if !userID.Valid {
		return false
	}
	m, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      userID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		return false
	}
	return m.Role == "owner"
}

// tierPickAgentID is the agent a tier pick on an assign write targets. Squads
// and other assignee types have no agent tier list, so they get a zero id and
// any tier pick fails closed.
func tierPickAgentID(assigneeType string, assigneeID pgtype.UUID) pgtype.UUID {
	if assigneeType != "agent" {
		return pgtype.UUID{}
	}
	return assigneeID
}

// writeTierPickError maps a refused tier pick to the right wire outcome: a
// plain-Agent pick is a bad request with an explicit message (M-647), every
// other unavailable-tier reason keeps the structured tier_unavailable block.
func (h *Handler) writeTierPickError(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrTierPickRequiresRole) {
		writeError(w, http.StatusBadRequest, service.ErrTierPickRequiresRole.Error())
		return
	}
	h.writeDispatchBlocked(w, http.StatusConflict, ReasonTierUnavailable)
}

// dispatchIssueRunWithTier is dispatchIssueRun with an M-359 explicit pick
// (tier picker or runtime+model override on the assign write).
func (h *Handler) dispatchIssueRunWithTier(ctx context.Context, issue db.Issue, trigger service.IssueRunTrigger, actorType, actorID, handoffNote string, override service.TierTriggerOverride, roleRequester pgtype.UUID) (DispatchStatus, DispatchReasonCode) {
	switch trigger.AssigneeType {
	case "agent":
		if actorType == "member" && issue.AssigneeID.Valid {
			h.TaskService.ClearCardTierFailuresForAgent(ctx, issue, issue.AssigneeID)
		}
		var mentionComments []string
		if run, ok := middleware.TaskRunFromContext(ctx); ok && run.TaskID.Valid {
			mentionComments = h.recentMentionCommentIDs(ctx, uuidToString(issue.ID), uuidToString(issue.AssigneeID), uuidToString(run.TaskID))
		}
		task, err := h.TaskService.EnqueueTaskForIssueWithTierHandoff(ctx, issue, handoffNote, roleRequester, trigger.WasCorrection, override)
		if err != nil {
			return issueEnqueueFailure(issue, issue.AssigneeID, err)
		}
		if len(mentionComments) > 0 {
			if run, ok := middleware.TaskRunFromContext(ctx); ok && run.TaskID.Valid {
				h.foldMentionCommentsIntoTask(ctx, task.ID, issue, issue.AssigneeID, mentionComments, run.TaskID)
			}
		}
		return DispatchQueued, ReasonQueued
	case "squad":
		return h.enqueueSquadLeaderTask(ctx, issue, actorType, actorID, handoffNote, trigger.WorkflowHandoff, trigger.WasCorrection)
	}
	return DispatchBlocked, ReasonTargetUnavailable
}

// issueEnqueueFailure types an enqueue error on the issue write path. A
// pending task that won the slot already covers the write; the service logs
// that coalesce at debug. Anything else is logged here.
func issueEnqueueFailure(issue db.Issue, agentID pgtype.UUID, err error) (DispatchStatus, DispatchReasonCode) {
	if errors.Is(err, service.ErrDuplicatePendingTask) {
		return DispatchCoalesced, ReasonCoalesced
	}
	log := slog.Default()
	if issue.AssigneeType.String == "squad" {
		log = log.With("squad_id", uuidToString(issue.AssigneeID))
	}
	log.Warn("issue write: run enqueue failed",
		"issue_id", uuidToString(issue.ID),
		"agent_id", uuidToString(agentID),
		"error", err,
	)
	if errors.Is(err, service.ErrIssueInTriage) {
		return DispatchBlocked, ReasonIssueInTriage
	}
	return DispatchBlocked, commentEnqueueFailureReason(err)
}

// memberActorUserID returns the acting member's user id as a pgtype.UUID when the
// actor is a member, and an invalid UUID otherwise (an agent actor id is not a
// human and must never become an accountable human). Used to thread the
// assign/promote actor into the attribution resolver (MUL-4302 §4).
func memberActorUserID(actorType, actorID string) pgtype.UUID {
	if actorType != "member" {
		return pgtype.UUID{}
	}
	uid, err := util.ParseUUID(actorID)
	if err != nil {
		return pgtype.UUID{}
	}
	return uid
}

// IssueTriggerPreviewRequest asks "if I apply this assignee and/or status to
// these issues (or create one), which runs will start". All fields are
// optional; a nil prospective field means "leave unchanged".
type IssueTriggerPreviewRequest struct {
	// IssueIDs are existing issues to evaluate (single assign, single status,
	// or a batch). Empty with IsCreate=true evaluates a candidate new issue.
	IssueIDs []string `json:"issue_ids"`
	// IsCreate previews a not-yet-persisted issue from AssigneeType/ID/Status.
	IsCreate     bool    `json:"is_create"`
	AssigneeType *string `json:"assignee_type"`
	AssigneeID   *string `json:"assignee_id"`
	Status       *string `json:"status"`
	// ProjectID places a create preview in a project, so its workflow's
	// starting status and starting-step handoff apply. (MUL-7420)
	ProjectID *string `json:"project_id,omitempty"`
}

// IssueTriggerPreviewItem is one issue that WILL start a run under the
// prospective write. AgentID is the runnable agent (squad leader for squads).
type IssueTriggerPreviewItem struct {
	IssueID string `json:"issue_id"`
	AgentID string `json:"agent_id"`
	Source  string `json:"source"`
}

// IssueTriggerPreviewResponse lists every issue that will enqueue plus a total
// the UI can show directly ("将启动 N 个"). Issues that will NOT start a run are
// simply absent, so total_count == len(triggers).
type IssueTriggerPreviewResponse struct {
	Triggers   []IssueTriggerPreviewItem `json:"triggers"`
	TotalCount int                       `json:"total_count"`
}

// PreviewIssueTrigger dry-runs WillEnqueueRun for a prospective issue write and
// returns the runs that would start, without any side effect. It is the single
// authority the four entry points (create / single assign / single status /
// batch) consult so the frontend never re-implements the enqueue rule
// (MUL-3375). Mirrors PreviewCommentTriggers.
func (h *Handler) PreviewIssueTrigger(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	workspaceID := h.resolveWorkspaceID(r)
	if workspaceID == "" {
		writeError(w, http.StatusBadRequest, "workspace is required")
		return
	}

	var req IssueTriggerPreviewRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.IssueIDs) > maxPreviewTriggerIssues {
		writeError(w, http.StatusBadRequest, "too many issue_ids")
		return
	}
	// MUL-8472: an issue or project the caller cannot see previews like an
	// unknown one.
	hidden, ok := h.requestHiddenProjects(w, r, workspaceID)
	if !ok {
		return
	}

	// Resolve the prospective assignee once — a malformed id is a deterministic
	// 400, never a silent miscount.
	var (
		newAssigneeType pgtype.Text
		newAssigneeID   pgtype.UUID
		hasNewAssignee  bool
	)
	if req.AssigneeType != nil && *req.AssigneeType != "" && req.AssigneeID != nil && *req.AssigneeID != "" {
		id, parseOK := parseUUIDOrBadRequest(w, *req.AssigneeID, "assignee_id")
		if !parseOK {
			return
		}
		newAssigneeType = pgtype.Text{String: *req.AssigneeType, Valid: true}
		newAssigneeID = id
		hasNewAssignee = true
	}

	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	resp := IssueTriggerPreviewResponse{Triggers: make([]IssueTriggerPreviewItem, 0)}

	appendTrigger := func(issue db.Issue, in service.IssueTriggerInput) {
		probe := h.issueTriggerPreviewProbe(r, actorType, actorID, workspaceID, issue)
		if trigger, ok := h.IssueService.WillEnqueueRun(r.Context(), in, probe); ok {
			resp.Triggers = append(resp.Triggers, IssueTriggerPreviewItem{
				IssueID: uuidToString(trigger.IssueID),
				AgentID: uuidToString(trigger.AgentID),
				Source:  string(trigger.Source),
			})
		}
	}

	if req.IsCreate {
		wsUUID, err := util.ParseUUID(workspaceID)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid workspace")
			return
		}
		status := "todo"
		if req.Status != nil && *req.Status != "" {
			status = *req.Status
		}
		candidate := db.Issue{
			WorkspaceID:  wsUUID,
			Status:       status,
			AssigneeType: newAssigneeType,
			AssigneeID:   newAssigneeID,
		}
		// Mirror CreateIssue's workflow handling: the starting column's
		// handoff when no assignee was picked. (MUL-7420)
		if req.ProjectID != nil && *req.ProjectID != "" {
			if projectUUID, err := util.ParseUUID(*req.ProjectID); err == nil && hidden.CanSeeProject(projectUUID) {
				if def, project, err := issueworkflow.ForProject(r.Context(), h.Queries, wsUUID, projectUUID); err == nil && def != nil {
					if step, ok := def.Step(candidate.Status); ok && step.HandsOff() && !hasNewAssignee {
						if t, id, ok := issueworkflow.ResolveHandler(step, project, actorType, parseUUID(actorID)); ok {
							candidate.AssigneeType = pgtype.Text{String: t, Valid: true}
							candidate.AssigneeID = id
						}
					}
				}
			}
		}
		appendTrigger(candidate, service.IssueTriggerInput{Issue: candidate, IsCreate: true})
		resp.TotalCount = len(resp.Triggers)
		writeJSON(w, http.StatusOK, resp)
		return
	}

	for _, rawID := range req.IssueIDs {
		issueUUID, err := util.ParseUUID(rawID)
		if err != nil {
			continue // malformed id contributes no trigger; deterministic
		}
		loaded, err := h.Queries.GetIssueInWorkspace(r.Context(), db.GetIssueInWorkspaceParams{
			ID:          issueUUID,
			WorkspaceID: parseUUID(workspaceID),
		})
		if err != nil || !hidden.CanSeeProject(loaded.ProjectID) {
			continue // cross-workspace / unknown / hidden id contributes no trigger
		}

		post := loaded
		in := service.IssueTriggerInput{PrevStatus: loaded.Status}
		if hasNewAssignee {
			post.AssigneeType = newAssigneeType
			post.AssigneeID = newAssigneeID
			in.AssigneeChanged = loaded.AssigneeType.String != newAssigneeType.String ||
				uuidToString(loaded.AssigneeID) != uuidToString(newAssigneeID)
		}
		if req.Status != nil && *req.Status != "" {
			post.Status = *req.Status
			in.StatusChanged = loaded.Status != *req.Status
			// A status that enters a workflow handoff step reassigns the
			// issue, exactly as UpdateIssue will. (MUL-7420)
			if !hasNewAssignee {
				params := db.UpdateIssueParams{
					ProjectID:    loaded.ProjectID,
					Status:       pgtype.Text{String: *req.Status, Valid: true},
					AssigneeType: loaded.AssigneeType,
					AssigneeID:   loaded.AssigneeID,
				}
				if hand, err := h.applyIssueWorkflow(r.Context(), h.Queries, loaded, &params, true, false, false, nil); err == nil && hand != nil {
					post.AssigneeType = params.AssigneeType
					post.AssigneeID = params.AssigneeID
					in.AssigneeChanged = true
					in.EnteredHandoffStep = true
				}
			}
		}
		in.Issue = post
		appendTrigger(post, in)
	}

	resp.TotalCount = len(resp.Triggers)
	writeJSON(w, http.StatusOK, resp)
}

// M-994 helpers: mention + assign coalescing (30s window, same actor).

func (h *Handler) recentMentionCommentIDs(ctx context.Context, issueID, agentID, actorTaskID string) []string {
	// M-994: Find recent mention tasks for this (issue, agent) within the 30s window.
	// Key on (issue_id, agent_id, created_at) + actor task ID from context, not delegated_from_task_id
	// which is only set for delegation-origin tasks (migration 184).
	// Restrict to status='queued' per migration 150 (only not-yet-started tasks can be folded).
	rows, err := h.DB.Query(ctx, `SELECT trigger_comment_id::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued' AND trigger_comment_id IS NOT NULL AND created_at > now() - interval '30 seconds' ORDER BY created_at DESC`, issueID, agentID)
	if err != nil {
		slog.Warn("M-994 recentMentionCommentIDs query failed", "error", err, "issue_id", issueID, "agent_id", agentID)
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			out = append(out, id)
		}
	}
	return out
}

func (h *Handler) recentAssignmentTask(ctx context.Context, issueID, agentID, actorTaskID string) string {
	// M-994: Find recent assignment task for this (issue, agent) within the 30s window.
	// Key on (issue_id, agent_id, created_at) + actor task ID from context, not delegated_from_task_id.
	// Restrict to status='queued' per migration 150 (only not-yet-started tasks can be folded).
	var id string
	err := h.DB.QueryRow(ctx, `SELECT id::text FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued' AND trigger_comment_id IS NULL AND created_at > now() - interval '30 seconds' ORDER BY created_at DESC LIMIT 1`, issueID, agentID).Scan(&id)
	if err != nil {
		if err.Error() != "no rows in result set" {
			slog.Warn("M-994 recentAssignmentTask query failed", "error", err, "issue_id", issueID, "agent_id", agentID)
		}
		return ""
	}
	return id
}

func (h *Handler) foldMentionCommentsIntoTask(ctx context.Context, taskID pgtype.UUID, issue db.Issue, agentID pgtype.UUID, mentionComments []string, actorTaskID pgtype.UUID) {
	if len(mentionComments) == 0 {
		return
	}
	primaryUUID, err := util.ParseUUID(mentionComments[0])
	if err != nil {
		slog.Warn("M-994 foldMentionCommentsIntoTask: invalid comment ID", "comment", mentionComments[0], "error", err)
		return
	}
	primary := primaryUUID
	var coalesced []pgtype.UUID
	for _, c := range mentionComments[1:] {
		if u, err := util.ParseUUID(c); err == nil {
			coalesced = append(coalesced, u)
		}
	}

	// Use transaction to ensure atomicity: if UPDATE fails, don't DELETE (Architect fix #3)
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		slog.Error("M-994 foldMentionCommentsIntoTask: failed to begin transaction", "error", err)
		return
	}
	defer tx.Rollback(ctx)

	// Drop the folded mention tasks before updating the survivor. Setting
	// trigger_comment_id fires the migration-451 BEFORE UPDATE trigger, which
	// rewrites comment_thread_id to the folded comment's thread root; while the
	// mention tasks still hold that pending slot the update hits
	// idx_one_pending_task_per_issue_agent_requested_tier (23505). Both statements
	// stay in one transaction, so a failed update rolls the delete back and a
	// trigger can never vanish (review item 3).
	_, err = tx.Exec(ctx, `DELETE FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued' AND trigger_comment_id = ANY($3::uuid[]) AND created_at > now() - interval '30 seconds'`, issue.ID, agentID, mentionComments)
	if err != nil {
		slog.Error("M-994 foldMentionCommentsIntoTask: failed to delete mention tasks", "issue_id", uuidToString(issue.ID), "agent_id", uuidToString(agentID), "error", err)
		return
	}

	// Update the surviving task with the folded comment IDs (queued only).
	_, err = tx.Exec(ctx, `UPDATE agent_task_queue SET trigger_comment_id = $2, coalesced_comment_ids = coalesced_comment_ids || $3::uuid[], trigger_summary = $4 WHERE id = $1 AND status = 'queued'`, taskID, primary, coalesced, h.TaskService.BuildCommentTriggerSummary(ctx, issue.WorkspaceID, primary))
	if err != nil {
		slog.Error("M-994 foldMentionCommentsIntoTask: failed to update task", "task_id", uuidToString(taskID), "error", err)
		return
	}

	if err := tx.Commit(ctx); err != nil {
		slog.Error("M-994 foldMentionCommentsIntoTask: failed to commit transaction", "error", err)
		return
	}

	// Emit structured log for coalescing (Architect requirement #6)
	slog.Info("M-994 coalesced mention comments into assignment task",
		"issue_id", uuidToString(issue.ID),
		"agent_id", uuidToString(agentID),
		"task_id", uuidToString(taskID),
		"folded_comment_count", len(mentionComments),
		"window_seconds", 30)
}
