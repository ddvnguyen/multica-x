package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/logger"
	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const protectedAgentRefusedMessage = "this agent is trusted: only a person, or an agent the workspace owner allowed to administer on human-prompted runs, can change what it is told to do; ask the user to do it themselves in Multica"

const protectedDependencyRefusedMessage = "a trusted agent depends on this: only a person, or an agent the workspace owner allowed to administer on human-prompted runs, can change it; ask the user to do it themselves in Multica"

const trustedAgentRefusedMessage = "this needs a person, or an agent the workspace owner allowed to administer on human-prompted runs: the run must have been started by a person's own action and every person behind it must be a workspace owner or admin; ask the user to do it themselves in Multica"

type trustedAgentContextKey struct{}

// AllowTrustedHumanTriggeredAgent guards the admin routes a trusted agent run
// may use. Human credentials pass as they do through RequireHumanActor. A
// task-token run passes only when authorizeTrustedAgent allows it. Every other
// machine credential is refused. Routes not wrapped in it, and so every
// membership, credential, billing and deletion route, stay human-only.
func (h *Handler) AllowTrustedHumanTriggeredAgent(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Actor-Source") {
		case "":
			next.ServeHTTP(w, r)
		case "task_token":
			workspaceID, err := util.ParseUUID(r.Header.Get("X-Workspace-ID"))
			if err != nil {
				writeError(w, http.StatusForbidden, trustedAgentRefusedMessage)
				return
			}
			allowed, err := h.authorizeTrustedAgent(r, workspaceID)
			if err != nil {
				slog.Warn("resolve trusted agent access failed", append(logger.RequestAttrs(r), "error", err)...)
				writeError(w, http.StatusInternalServerError, "failed to resolve access")
				return
			}
			if !allowed {
				writeError(w, http.StatusForbidden, trustedAgentRefusedMessage)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), trustedAgentContextKey{}, workspaceID)))
		default:
			writeError(w, http.StatusForbidden, humanActorOnlyMessage)
		}
	})
}

// isTrustedAgentRequest reports whether AllowTrustedHumanTriggeredAgent
// admitted r as an agent run, so a handler's own agent refusal must yield.
func isTrustedAgentRequest(r *http.Request) bool {
	workspaceID, ok := r.Context().Value(trustedAgentContextKey{}).(pgtype.UUID)
	return ok && uuidToString(workspaceID) == r.Header.Get("X-Workspace-ID")
}

// sentField reports whether the request body named field. encoding/json
// matches keys case-insensitively, so any casing counts.
func sentField(rawFields map[string]json.RawMessage, field string) bool {
	for key := range rawFields {
		if strings.EqualFold(key, field) {
			return true
		}
	}
	return false
}

// requireTrustedAutomationOwner admits only the workspace owner acting with
// their own credential to change an agent's trusted-automation opt-ins.
func (h *Handler) requireTrustedAutomationOwner(w http.ResponseWriter, r *http.Request, actorType, workspaceID string) bool {
	const refused = "only the workspace owner, signed in themselves, can change trusted automation settings"
	if r.Header.Get("X-Actor-Source") != "" || actorType != "member" {
		writeError(w, http.StatusForbidden, refused)
		return false
	}
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return false
	}
	if member.Role != "owner" {
		writeError(w, http.StatusForbidden, refused)
		return false
	}
	return true
}

// authorizeTrustedAgent reports whether r is an agent run that may administer
// workspaceID: its agent opted in, a person's own action started the run, and
// every person behind it is an owner or admin there. Each admission is written
// to the audit log, so call it only for an action that needs it.
func (h *Handler) authorizeTrustedAgent(r *http.Request, workspaceID pgtype.UUID) (bool, error) {
	run, ok := h.taskRun(r)
	if !ok || !run.AllowHumanTriggeredAdmin {
		return false, nil
	}
	prompted, err := run.HumanPrompted(r.Context(), h.Queries, middleware.PromptOptInAdmin)
	if err != nil || !prompted {
		return false, err
	}
	member, err := h.Queries.GetMemberByUserAndWorkspace(r.Context(), db.GetMemberByUserAndWorkspaceParams{
		UserID: run.RuntimeOwnerID, WorkspaceID: workspaceID,
	})
	if err == nil {
		member, err = run.CapRole(r.Context(), h.Queries, member)
	}
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, middleware.ErrTaskRunPersonNotMember) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !roleAllowed(member.Role, "owner", "admin") {
		return false, nil
	}
	slog.Info("audit: trusted agent admin action",
		"agent_id", r.Header.Get("X-Agent-ID"),
		"task_id", r.Header.Get("X-Task-ID"),
		"originator_id", uuidToString(run.OriginatorID),
		"workspace_id", uuidToString(workspaceID),
		"method", r.Method,
		"path", r.URL.Path,
	)
	return true, nil
}

// protectedAgent reports whether agent needs a person's own action — or a
// trusted agent run's — to change what it is told to do (M-752 R5). That is an
// agent with either trusted-automation opt-in on, or a Role such an agent
// implements: a Role's instructions and skills are handed to every agent that
// implements it, so changing the Role changes those agents.
func (h *Handler) protectedAgent(ctx context.Context, agent db.Agent) (bool, error) {
	return service.ProtectedAgent(ctx, h.Queries, agent)
}

// machineMayAdminister reports whether r may change what a protected agent is
// told to do: a person always may; a machine credential only when its run's
// agent opted in, a person's own action started the run's chain, and every
// delegator in that chain holds the same opt-in. The trusted-admin wrapper
// records that decision once on the routes it wraps; handlers call this
// directly on routes it does not wrap.
func (h *Handler) machineMayAdminister(r *http.Request, workspaceID pgtype.UUID) (bool, error) {
	if !isMachineCredentialActor(r) {
		return true, nil
	}
	if isTrustedAgentRequest(r) {
		return true, nil
	}
	return h.authorizeTrustedAgent(r, workspaceID)
}

// trustedRunInContext reports whether the machine run behind ctx is a trusted
// admin run: its own agent holds the opt-in, a person's own action started its
// chain, and every delegator in that chain holds the same opt-in (M-752 R4).
// It reads fail-closed when no run is in context.
func (h *Handler) trustedRunInContext(ctx context.Context) bool {
	run, ok := middleware.TaskRunFromContext(ctx)
	if !ok || !run.AllowHumanTriggeredAdmin {
		return false
	}
	prompted, err := run.HumanPrompted(ctx, h.Queries, middleware.PromptOptInAdmin)
	if err != nil {
		return false
	}
	return prompted
}

// refuseProtectedAgentWrite refuses a machine credential that is not a trusted
// agent run from changing a protected agent at all — no field list, so a field
// added later is guarded without anyone remembering to add it (M-752 R5). A
// person always passes. It returns true when it has written a refusal.
func (h *Handler) refuseProtectedAgentWrite(w http.ResponseWriter, r *http.Request, agent db.Agent) bool {
	if !isMachineCredentialActor(r) {
		return false
	}
	protected, err := h.protectedAgent(r.Context(), agent)
	if err != nil {
		slog.Warn("resolve protected agent failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	allowed, err := h.machineMayAdminister(r, agent.WorkspaceID)
	if err != nil {
		slog.Warn("resolve trusted agent access failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if allowed {
		return false
	}
	writeError(w, http.StatusForbidden, protectedAgentRefusedMessage)
	return true
}

// refuseProtectedSkillWrite refuses a machine credential from rewriting a
// skill while any protected agent has it bound (M-752 R5): its content is part
// of what those agents are told to do. A skill no protected agent uses stays
// editable by any run that may manage it.
func (h *Handler) refuseProtectedSkillWrite(w http.ResponseWriter, r *http.Request, skill db.Skill) bool {
	if !isMachineCredentialActor(r) {
		return false
	}
	protected, err := h.Queries.SkillHasProtectedAgent(r.Context(), skill.ID)
	if err != nil {
		slog.Warn("resolve protected skill failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	allowed, err := h.machineMayAdminister(r, skill.WorkspaceID)
	if err != nil {
		slog.Warn("resolve trusted agent access failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if allowed {
		return false
	}
	writeError(w, http.StatusForbidden, protectedDependencyRefusedMessage)
	return true
}

// protectedSquad reports whether the squad leads with a protected agent (M-752
// R6): squad instructions are appended to the leader's prompt when it claims a
// task, so they are part of what that agent is told to do.
func (h *Handler) protectedSquad(ctx context.Context, squad db.Squad) (bool, error) {
	leader, err := h.Queries.GetAgent(ctx, squad.LeaderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if leader.WorkspaceID != squad.WorkspaceID {
		return false, nil
	}
	return h.protectedAgent(ctx, leader)
}

// refuseProtectedSquadWrite refuses a machine credential from changing a squad
// whose current leader — or the leader it is being moved to — is protected
// (M-752 R6). It returns true when it has written a refusal.
func (h *Handler) refuseProtectedSquadWrite(w http.ResponseWriter, r *http.Request, squad db.Squad, nextLeaderID pgtype.UUID) bool {
	if !isMachineCredentialActor(r) {
		return false
	}
	protected, err := h.protectedSquad(r.Context(), squad)
	if err == nil && !protected && nextLeaderID.Valid && nextLeaderID != squad.LeaderID {
		var next db.Agent
		next, err = h.Queries.GetAgent(r.Context(), nextLeaderID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err == nil && next.WorkspaceID == squad.WorkspaceID {
			protected, err = h.protectedAgent(r.Context(), next)
		}
	}
	if err != nil {
		slog.Warn("resolve protected squad failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	allowed, err := h.machineMayAdminister(r, squad.WorkspaceID)
	if err != nil {
		slog.Warn("resolve trusted agent access failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if allowed {
		return false
	}
	writeError(w, http.StatusForbidden, protectedDependencyRefusedMessage)
	return true
}

// automationTarget is the agent or squad an autopilot dispatches to.
type automationTarget struct {
	kind string
	id   pgtype.UUID
}

// refuseProtectedAutomationWrite refuses a machine credential from changing an
// autopilot whose current assignment — or the one it is being moved to —
// reaches a protected agent (M-752 R6): the autopilot description is the task
// text of the run a person's "run now" makes prompted, so it is part of what
// that agent is told to do. It returns true when it has written a refusal.
func (h *Handler) refuseProtectedAutomationWrite(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, targets ...automationTarget) bool {
	if !isMachineCredentialActor(r) {
		return false
	}
	protected := false
	for _, target := range targets {
		if !target.id.Valid {
			continue
		}
		var isProtected bool
		var err error
		switch target.kind {
		case "agent":
			var agent db.Agent
			agent, err = h.Queries.GetAgent(r.Context(), target.id)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err == nil && agent.WorkspaceID == workspaceID {
				isProtected, err = h.protectedAgent(r.Context(), agent)
			}
		case "squad":
			var squad db.Squad
			squad, err = h.Queries.GetSquad(r.Context(), target.id)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err == nil && squad.WorkspaceID == workspaceID {
				isProtected, err = h.protectedSquad(r.Context(), squad)
			}
		default:
			continue
		}
		if err != nil {
			slog.Warn("resolve protected autopilot target failed", append(logger.RequestAttrs(r), "error", err)...)
			writeError(w, http.StatusInternalServerError, "failed to resolve access")
			return true
		}
		if isProtected {
			protected = true
			break
		}
	}
	if !protected {
		return false
	}
	allowed, err := h.machineMayAdminister(r, workspaceID)
	if err != nil {
		slog.Warn("resolve trusted agent access failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if allowed {
		return false
	}
	writeError(w, http.StatusForbidden, protectedDependencyRefusedMessage)
	return true
}
