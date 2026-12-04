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
	prompted, err := run.HumanPrompted(r.Context(), h.Queries)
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
