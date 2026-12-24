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
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const protectedAgentRefusedMessage = "this agent is trusted: only a person, or an agent the workspace owner allowed to administer on human-prompted runs, can change what it is told to do; ask the user to do it themselves in Multica"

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
		case "agent_token":
			// M-1145: an admin-scoped mag_ token (minted by the workspace
			// owner, bound to this workspace by the auth middleware) is
			// admitted with an audit entry. An ordinary worker token is
			// still refused like every other machine credential.
			if !adminScopedAgentToken(r) {
				writeError(w, http.StatusForbidden, humanActorOnlyMessage)
				return
			}
			workspaceID, err := util.ParseUUID(r.Header.Get("X-Workspace-ID"))
			if err != nil {
				writeError(w, http.StatusForbidden, humanActorOnlyMessage)
				return
			}
			auditAdminScopedAction(r)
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

// adminScopedAgentToken reports whether r is a mag_ agent token minted with the
// explicit admin scope (M-1145): X-Actor-Source is the server-set
// "agent_token" and X-Actor-Scope the server-set "admin" from the token row.
// Only the auth middleware sets either header; it strips client copies first.
func adminScopedAgentToken(r *http.Request) bool {
	return r.Header.Get("X-Actor-Source") == "agent_token" && r.Header.Get("X-Actor-Scope") == "admin"
}

// auditAdminScopedAction writes one audit entry for a config action taken by
// an admin-scoped agent token: which agent, which workspace, method and path.
// Never the token value. The wrapper and the direct guards each call it once per
// request (the wrapper admits first, so the direct guard then returns early).
func auditAdminScopedAction(r *http.Request) {
	slog.Info("audit: admin-scoped agent token action",
		"agent_id", r.Header.Get("X-Agent-ID"),
		"workspace_id", r.Header.Get("X-Workspace-ID"),
		"method", r.Method,
		"path", r.URL.Path,
	)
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
	allowed, err := h.trustedRunAdmitted(r.Context(), workspaceID)
	if err != nil || !allowed {
		return allowed, err
	}
	run, _ := h.taskRun(r)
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

// trustedRunAdmitted reports whether the run behind ctx may administer
// workspaceID: its agent opted in, a person's own action started the run, and
// every person behind it is an owner or admin there. authorizeTrustedAgent
// reports the same from a request and writes the audit entry; the steer and
// wakeup guards, which hold a context rather than a request, call this.
func (h *Handler) trustedRunAdmitted(ctx context.Context, workspaceID pgtype.UUID) (bool, error) {
	run, ok := middleware.TaskRunFromContext(ctx)
	if !ok || !run.AllowHumanTriggeredAdmin {
		return false, nil
	}
	prompted, err := run.HumanPrompted(ctx, h.Queries, middleware.PromptOptInAdmin)
	if err != nil || !prompted {
		return false, err
	}
	member, err := h.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID: run.RuntimeOwnerID, WorkspaceID: workspaceID,
	})
	if err == nil {
		member, err = run.CapRole(ctx, h.Queries, member)
	}
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, middleware.ErrTaskRunPersonNotMember) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return roleAllowed(member.Role, "owner", "admin"), nil
}

// requireTrustedAgentWrite refuses a machine credential that is not a trusted
// agent run the run itself proves, for a change to what a protected agent is
// told to do (M-752 R5/R6). The route wrapper is only a fast path; a route it
// does not wrap still passes the same proof here, and the check fails closed.
// It returns true when it has written a refusal.
func (h *Handler) requireTrustedAgentWrite(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID) bool {
	if !isMachineCredentialActor(r) || isTrustedAgentRequest(r) {
		return false
	}
	// M-1145: an admin-scoped mag_ token (workspace owner minted) may change a
	// protected target on routes that do not carry the wrapper middleware;
	// the bound workspace is already enforced by the auth middleware.
	if adminScopedAgentToken(r) {
		auditAdminScopedAction(r)
		return false
	}
	admitted, err := h.trustedRunAdmitted(r.Context(), workspaceID)
	if err != nil {
		slog.Warn("resolve trusted agent write failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if admitted {
		return false
	}
	writeError(w, http.StatusForbidden, protectedAgentRefusedMessage)
	return true
}

// protectedAgent reports whether agent needs a person's own action — or a
// trusted agent run's — to change what it is told to do (M-752 R5).
func (h *Handler) protectedAgent(ctx context.Context, agent db.Agent) (bool, error) {
	return middleware.ProtectedAgent(ctx, h.Queries, agent)
}

// refuseProtectedAgentWrite refuses a machine credential that is not a trusted
// agent run the wrapper admitted from changing a protected agent at all — no
// field list, so a field added later is guarded without anyone remembering to
// add it (M-752 R5). A person always passes. It returns true when it has
// written a refusal.
func (h *Handler) refuseProtectedAgentWrite(w http.ResponseWriter, r *http.Request, agent db.Agent) bool {
	if !isMachineCredentialActor(r) {
		return false
	}
	if isTrustedAgentRequest(r) {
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
	return h.requireTrustedAgentWrite(w, r, agent.WorkspaceID)
}

// refuseProtectedSquadWrite refuses a machine credential that is not a trusted
// agent run from changing a squad whose leader is a protected agent (M-752 R6):
// the squad's instructions and membership are appended to the leader's prompt at
// claim, so editing either changes what that agent is told to do. A person
// always passes. It returns true when it has written a refusal.
func (h *Handler) refuseProtectedSquadWrite(w http.ResponseWriter, r *http.Request, squad db.Squad) bool {
	if !isMachineCredentialActor(r) || isTrustedAgentRequest(r) {
		return false
	}
	protected, err := h.protectedSquadLeader(r.Context(), squad)
	if err != nil {
		slog.Warn("resolve protected squad leader failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	return h.requireTrustedAgentWrite(w, r, squad.WorkspaceID)
}

// protectedSquadLeader reports whether the squad's leader is a protected agent
// (M-752 R6).
func (h *Handler) protectedSquadLeader(ctx context.Context, squad db.Squad) (bool, error) {
	if !squad.LeaderID.Valid {
		return false, nil
	}
	leader, err := h.Queries.GetAgent(ctx, squad.LeaderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return h.protectedAgent(ctx, leader)
}

// refuseProtectedAssigneeWrite refuses a machine credential that is not a
// trusted agent run from changing an autopilot in workspaceID whose old or
// new assignee is a
// protected agent — or a squad with a protected leader (M-752 R6). The
// autopilot's description is the task text a human "run now" turns into a
// prompted run. A person always passes. It returns true when it has written a
// refusal.
func (h *Handler) refuseProtectedAssigneeWrite(w http.ResponseWriter, r *http.Request, workspaceID pgtype.UUID, assigneeType string, assigneeID pgtype.UUID) bool {
	if !isMachineCredentialActor(r) || isTrustedAgentRequest(r) {
		return false
	}
	protected, err := h.protectedAssignee(r.Context(), assigneeType, assigneeID)
	if err != nil {
		slog.Warn("resolve protected autopilot assignee failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	return h.requireTrustedAgentWrite(w, r, workspaceID)
}

// protectedAssignee reports whether a run assignee — an agent, or a squad
// whose leader is a protected agent — is protected (M-752 R6).
func (h *Handler) protectedAssignee(ctx context.Context, assigneeType string, assigneeID pgtype.UUID) (bool, error) {
	if !assigneeID.Valid {
		return false, nil
	}
	switch assigneeType {
	case "agent":
		agent, err := h.Queries.GetAgent(ctx, assigneeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return h.protectedAgent(ctx, agent)
	case "squad":
		squad, err := h.Queries.GetSquad(ctx, assigneeID)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return h.protectedSquadLeader(ctx, squad)
	}
	return false, nil
}

// refuseProtectedSkillWrite refuses a machine credential that is not a trusted
// agent run from changing a skill a protected agent is told by (M-752 R5): the
// skill's content is part of what that agent knows, so writing it changes what
// the agent is told to do. A person always passes. It returns true when it has
// written a refusal.
func (h *Handler) refuseProtectedSkillWrite(w http.ResponseWriter, r *http.Request, skillID pgtype.UUID) bool {
	if !isMachineCredentialActor(r) || isTrustedAgentRequest(r) {
		return false
	}
	protected, err := h.Queries.SkillHasProtectedAgent(r.Context(), skillID)
	if err != nil {
		slog.Warn("resolve protected skill failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	if !protected {
		return false
	}
	skill, err := h.Queries.GetSkill(r.Context(), skillID)
	if err != nil {
		slog.Warn("load protected skill failed", append(logger.RequestAttrs(r), "error", err)...)
		writeError(w, http.StatusInternalServerError, "failed to resolve access")
		return true
	}
	return h.requireTrustedAgentWrite(w, r, skill.WorkspaceID)
}
