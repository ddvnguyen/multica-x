package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/issueposition"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
)

// MMX Threads (M-1062, Rec 4 Phase 4A): per-project and workspace threads
// backed by hidden issue rows. A thread IS an issue (comments, reactions,
// WS broadcasts and the task queue are all reused upstream); the single
// fork-owned mmx_thread row records the scope, the backing issue, and the
// individual agents/roles an owner/admin may trigger from it.
//
// Trigger policy (Owner decisions on M-1062 / M-1001):
//   - Non-admin members (and every agent/autopilot) may read and post plain
//     comments, but NEVER trigger an agent from a Thread.
//   - An owner/admin member may trigger an individual agent/role only when
//     that agent (or the role it implements) is in allowed_agent_ids.
//   - @squad mentions are always blocked in Threads (individuals only).
// The gate stays enforced for existing backing issues even when the
// mmx_threads flag is off, so turning the flag off can never make a
// backing issue suddenly fire agents.

type mmxThreadResponse struct {
	ID              string   `json:"id"`
	WorkspaceID     string   `json:"workspace_id"`
	ProjectID       string   `json:"project_id,omitempty"`
	IssueID         string   `json:"issue_id"`
	AllowedAgentIDs []string `json:"allowed_agent_ids"`
	CanManage       bool     `json:"can_manage"`
}

func mmxThreadToResponse(row db.MmxThread, canManage bool) mmxThreadResponse {
	allowed := make([]string, 0, len(row.AllowedAgentIds))
	for _, id := range row.AllowedAgentIds {
		allowed = append(allowed, uuidToString(id))
	}
	return mmxThreadResponse{
		ID:              uuidToString(row.ID),
		WorkspaceID:     uuidToString(row.WorkspaceID),
		ProjectID:       uuidToString(row.ProjectID),
		IssueID:         uuidToString(row.IssueID),
		AllowedAgentIDs: allowed,
		CanManage:       canManage,
	}
}

// mmxThreadCanManage reports whether the caller may edit thread policy:
// a workspace owner/admin member. Agents never manage policy.
func (h *Handler) mmxThreadCanManage(r *http.Request, wsID pgtype.UUID) bool {
	userID := requestUserID(r)
	if userID == "" {
		return false
	}
	ws := uuidToString(wsID)
	actorType, _ := h.resolveActor(r, userID, ws)
	if actorType != "member" {
		return false
	}
	member, err := h.getWorkspaceMember(r.Context(), userID, ws)
	if err != nil {
		return false
	}
	return roleAllowed(member.Role, "owner", "admin")
}

func (h *Handler) getMmxThreadByScope(ctx context.Context, wsID, projectID pgtype.UUID) (db.MmxThread, error) {
	if !projectID.Valid {
		return h.Queries.GetMmxWorkspaceThread(ctx, wsID)
	}
	return h.Queries.GetMmxProjectThread(ctx, db.GetMmxProjectThreadParams{
		WorkspaceID: wsID,
		ProjectID:   projectID,
	})
}

// resolveMmxThread handles GET /mmx/threads/resolve?project_id=<uuid|empty>.
// It lazily creates the backing issue + mmx_thread row exactly once
// (concurrency-safe on the partial unique indexes) and returns the thread.
func (h *Handler) resolveMmxThread(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	var projectID pgtype.UUID
	title := "Workspace Thread"
	description := "Workspace thread backed by this issue. Comments here are the workspace-wide conversation; agents only run when an owner or admin triggers an allowed agent."
	if raw := r.URL.Query().Get("project_id"); raw != "" {
		pid, ok := parseUUIDOrBadRequest(w, raw, "project_id")
		if !ok {
			return
		}
		projectID = pid
		hidden, ok := h.requestHiddenProjects(w, r, uuidToString(ws))
		if !ok {
			return
		}
		if !hidden.CanSeeProject(projectID) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		project, err := h.Queries.GetProjectInWorkspace(r.Context(), db.GetProjectInWorkspaceParams{
			ID:          projectID,
			WorkspaceID: ws,
		})
		if err != nil {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
		title = project.Title + " Thread"
		description = "Project thread backed by this issue. Comments here are the project conversation; agents only run when an owner or admin triggers an allowed agent."
	}

	if row, err := h.getMmxThreadByScope(r.Context(), ws, projectID); err == nil {
		writeJSON(w, http.StatusOK, mmxThreadToResponse(row, h.mmxThreadCanManage(r, ws)))
		return
	} else if !errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusInternalServerError, "failed to load thread")
		return
	}

	creatorType, creatorID := h.resolveActor(r, requestUserID(r), uuidToString(ws))
	creatorUUID, err := util.ParseUUID(creatorID)
	if err != nil {
		// Agent/admin callers without a resolvable actor still need a
		// creator row; fall back to the requesting user.
		creatorType = "member"
		creatorUUID, err = util.ParseUUID(requestUserID(r))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to resolve thread creator")
			return
		}
	}

	row, err := h.createMmxThread(r.Context(), ws, projectID, title, description, creatorType, creatorUUID)
	if err != nil {
		// A concurrent resolve won the unique-index race: roll back and
		// return the winner instead of erroring.
		if existing, getErr := h.getMmxThreadByScope(r.Context(), ws, projectID); getErr == nil {
			writeJSON(w, http.StatusOK, mmxThreadToResponse(existing, h.mmxThreadCanManage(r, ws)))
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to create thread")
		return
	}
	writeJSON(w, http.StatusOK, mmxThreadToResponse(row, h.mmxThreadCanManage(r, ws)))
}

func (h *Handler) createMmxThread(ctx context.Context, wsID, projectID pgtype.UUID, title, description, creatorType string, creatorID pgtype.UUID) (db.MmxThread, error) {
	tx, err := h.TxStarter.Begin(ctx)
	if err != nil {
		return db.MmxThread{}, err
	}
	defer tx.Rollback(ctx)
	qtx := h.Queries.WithTx(tx)

	number, err := qtx.IncrementIssueCounter(ctx, wsID)
	if err != nil {
		return db.MmxThread{}, err
	}
	position, err := issueposition.NextTopPosition(ctx, tx, wsID, "backlog")
	if err != nil {
		return db.MmxThread{}, err
	}
	issue, err := qtx.CreateIssue(ctx, db.CreateIssueParams{
		ID:          dbid.NewV7(),
		WorkspaceID: wsID,
		Title:       title,
		Description: pgtype.Text{String: description, Valid: true},
		Status:      "backlog",
		Priority:    "none",
		CreatorType: creatorType,
		CreatorID:   creatorID,
		Position:    position,
		Number:      number,
		ProjectID:   projectID,
	})
	if err != nil {
		return db.MmxThread{}, err
	}
	row, err := qtx.CreateMmxThread(ctx, db.CreateMmxThreadParams{
		WorkspaceID:     wsID,
		IssueID:         issue.ID,
		ProjectID:       projectID,
		AllowedAgentIds: []pgtype.UUID{},
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// Lost the create race; the caller re-reads the winner.
			return db.MmxThread{}, err
		}
		return db.MmxThread{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return db.MmxThread{}, err
	}
	return row, nil
}

type mmxThreadPolicyRequest struct {
	AllowedAgentIDs []string `json:"allowed_agent_ids"`
}

// listMmxThreads handles GET /mmx/threads: the scopes' backing issue ids, so
// a client can send a link to one of them (a notification, /issues/<key>) to
// the Threads page instead of the plain issue view. Creates nothing.
func (h *Handler) listMmxThreads(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	hidden, ok := h.requestHiddenProjects(w, r, uuidToString(ws))
	if !ok {
		return
	}
	rows, err := h.Queries.ListMmxThreads(r.Context(), ws)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list threads")
		return
	}
	canManage := h.mmxThreadCanManage(r, ws)
	threads := make([]mmxThreadResponse, 0, len(rows))
	for _, row := range rows {
		if row.ProjectID.Valid && !hidden.CanSeeProject(row.ProjectID) {
			continue
		}
		threads = append(threads, mmxThreadToResponse(row, canManage))
	}
	writeJSON(w, http.StatusOK, map[string]any{"threads": threads})
}

// updateMmxThreadPolicy handles PUT /mmx/threads/{threadId}/policy.
// Owner/admin members only; every id must be a live individual agent or
// role in this workspace. Squads are rejected by construction: a squad id
// is not an agent row, so GetAgentInWorkspace misses it.
func (h *Handler) updateMmxThreadPolicy(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	if !h.mmxThreadCanManage(r, ws) {
		writeError(w, http.StatusForbidden, "insufficient permissions")
		return
	}
	threadID, ok := parseUUIDOrBadRequest(w, chi.URLParam(r, "threadId"), "threadId")
	if !ok {
		return
	}
	thread, err := h.Queries.GetMmxThreadByID(r.Context(), db.GetMmxThreadByIDParams{
		ID:          threadID,
		WorkspaceID: ws,
	})
	if err != nil {
		writeError(w, http.StatusNotFound, "thread not found")
		return
	}
	// A project thread answers like a missing one to callers who cannot
	// see its (private) project — same rule as resolve.
	if thread.ProjectID.Valid {
		hidden, ok := h.requestHiddenProjects(w, r, uuidToString(ws))
		if !ok {
			return
		}
		if !hidden.CanSeeProject(thread.ProjectID) {
			writeError(w, http.StatusNotFound, "thread not found")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req mmxThreadPolicyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	allowed := make([]pgtype.UUID, 0, len(req.AllowedAgentIDs))
	seen := map[string]struct{}{}
	for _, raw := range req.AllowedAgentIDs {
		id, ok := parseUUIDOrBadRequest(w, raw, "allowed_agent_ids")
		if !ok {
			return
		}
		key := uuidToString(id)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		agent, err := h.Queries.GetAgentInWorkspace(r.Context(), db.GetAgentInWorkspaceParams{
			ID:          id,
			WorkspaceID: ws,
		})
		if err != nil || agent.ArchivedAt.Valid {
			writeError(w, http.StatusBadRequest, "allowed_agent_ids must reference live agents or roles in this workspace")
			return
		}
		allowed = append(allowed, id)
	}
	row, err := h.Queries.UpdateMmxThreadPolicy(r.Context(), db.UpdateMmxThreadPolicyParams{
		ID:              threadID,
		WorkspaceID:     ws,
		AllowedAgentIds: allowed,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to update thread policy")
		return
	}
	writeJSON(w, http.StatusOK, mmxThreadToResponse(row, true))
}

// mmxThreadExclusionPredicate hides thread backing issues from every
// normal issue listing (alias `i` required at the call site).
const mmxThreadExclusionPredicate = "NOT EXISTS (SELECT 1 FROM mmx_thread mt WHERE mt.issue_id = i.id)"

// mmxThreadCommentExclusionPredicate is the same exclusion for queries
// aliased on the comment row (`c`).
const mmxThreadCommentExclusionPredicate = "NOT EXISTS (SELECT 1 FROM mmx_thread mt WHERE mt.issue_id = c.issue_id)"

// --- Trigger gate -------------------------------------------------------

func (h *Handler) mmxThreadForIssue(ctx context.Context, issue db.Issue) (db.MmxThread, bool) {
	row, err := h.Queries.GetMmxThreadByIssueID(ctx, db.GetMmxThreadByIssueIDParams{
		IssueID:     issue.ID,
		WorkspaceID: issue.WorkspaceID,
	})
	if err != nil {
		return db.MmxThread{}, false
	}
	return row, true
}

// isMmxThreadIssue backs the UpdateIssue/DeleteIssue guards: thread
// backing issues are system-owned and cannot be manually mutated or
// deleted through the normal issue APIs.
func (h *Handler) isMmxThreadIssue(ctx context.Context, wsID, issueID pgtype.UUID) bool {
	ok, err := h.Queries.IsMmxThreadIssue(ctx, db.IsMmxThreadIssueParams{
		IssueID:     issueID,
		WorkspaceID: wsID,
	})
	return err == nil && ok
}

func blockMmxThreadTarget(t *commentMentionTarget) {
	t.ExecAgentID = ""
	t.ExecTierID = ""
	t.Status = DispatchBlocked
	t.ReasonCode = ReasonInvocationNotAllowed
	t.unusable = nil
}

// applyMmxThreadTriggerGate implements the Thread hard trigger policy on
// the resolved comment triggers. It is a no-op for non-Thread issues and
// runs regardless of the mmx_threads flag for existing Thread rows.
func (h *Handler) applyMmxThreadTriggerGate(ctx context.Context, issue db.Issue, triggers []commentAgentTrigger, targets []commentMentionTarget, actorType, actorID string) ([]commentAgentTrigger, []commentMentionTarget) {
	thread, isThread := h.mmxThreadForIssue(ctx, issue)
	if !isThread {
		return triggers, targets
	}
	allowed := make(map[string]struct{}, len(thread.AllowedAgentIds))
	for _, id := range thread.AllowedAgentIds {
		allowed[uuidToString(id)] = struct{}{}
	}

	canTrigger := false
	if actorType == "member" {
		if member, err := h.getWorkspaceMember(ctx, actorID, uuidToString(issue.WorkspaceID)); err == nil {
			canTrigger = roleAllowed(member.Role, "owner", "admin")
		}
	}
	if !canTrigger {
		for i := range targets {
			blockMmxThreadTarget(&targets[i])
		}
		return nil, targets
	}

	kept := triggers[:0]
	allowedExec := map[string]struct{}{}
	for _, trigger := range triggers {
		if trigger.Squad != nil {
			continue
		}
		if _, ok := allowed[uuidToString(trigger.Agent.ID)]; ok {
			kept = append(kept, trigger)
			allowedExec[uuidToString(trigger.Agent.ID)] = struct{}{}
			continue
		}
		if trigger.Agent.ImplementsRoleID.Valid {
			if _, ok := allowed[uuidToString(trigger.Agent.ImplementsRoleID)]; ok {
				kept = append(kept, trigger)
				allowedExec[uuidToString(trigger.Agent.ID)] = struct{}{}
			}
		}
	}
	for i := range targets {
		t := &targets[i]
		if t.TargetType == "squad" {
			blockMmxThreadTarget(t)
			continue
		}
		if t.ExecAgentID == "" {
			// Already refused by the resolver for another reason; keep
			// that verdict instead of relabelling it.
			continue
		}
		if _, ok := allowedExec[t.ExecAgentID]; !ok {
			blockMmxThreadTarget(t)
		}
	}
	return kept, targets
}

// applyMmxThreadFallbackGate is the gate for implicit fallback triggers
// (no explicit-mention targets): Thread comments from non-owner/admin
// members and from agents/autopilots never start a run.
func (h *Handler) applyMmxThreadFallbackGate(ctx context.Context, issue db.Issue, triggers []commentAgentTrigger, actorType, actorID string) []commentAgentTrigger {
	gated, _ := h.applyMmxThreadTriggerGate(ctx, issue, triggers, nil, actorType, actorID)
	return gated
}

// RequireMmxThreads gates the thread routes (mmx_threads, default off).
func (h *Handler) RequireMmxThreads(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxThreadsEnabled, next)
}

// RegisterThreadRoutes registers M-1062 routes on a workspace router.
func (h *Handler) RegisterThreadRoutes(r chi.Router) {
	r.With(h.RequireMmxThreads).Get("/mmx/threads", h.listMmxThreads)
	r.With(h.RequireMmxThreads).Get("/mmx/threads/resolve", h.resolveMmxThread)
	r.With(h.RequireMmxThreads).Put("/mmx/threads/{threadId}/policy", h.updateMmxThreadPolicy)
}
