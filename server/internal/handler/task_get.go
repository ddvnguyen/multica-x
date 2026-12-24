package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/middleware"
)

// GetTaskByUser returns one run (agent task) by task id to a member who may
// read it (M-1145). It reuses loadTaskForUser for the workspace, project,
// private-chat, private-doc and private-agent gates, and answers the same
// AgentTaskResponse shape as the issue execution log and agent task list, so
// an MMX MCP `get_run` call can inspect status, error/failure reason, timing,
// issue linkage and attribution without knowing the issue or agent first.
func (h *Handler) GetTaskByUser(w http.ResponseWriter, r *http.Request) {
	task, ok := h.loadTaskForUser(w, r)
	if !ok {
		return
	}
	workspaceID := middleware.WorkspaceIDFromContext(r.Context())
	resp := []AgentTaskResponse{taskToResponse(task, workspaceID)}
	h.hydrateTaskTierNames(r.Context(), workspaceID, resp)
	h.hydrateTaskAttributions(r.Context(), attributionsOf(resp))
	writeJSON(w, http.StatusOK, resp[0])
}
