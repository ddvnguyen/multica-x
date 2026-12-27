package handler

import (
	"net/http"
)

// allowActForCreator enforces that only a workspace owner may grant the
// act_for_creator switch when minting an agent token (M-1195).
func (h *Handler) allowActForCreator(w http.ResponseWriter, r *http.Request, workspaceID string, requested bool) bool {
	if !requested {
		return true
	}
	member, ok := h.workspaceMember(w, r, workspaceID)
	if !ok {
		return false
	}
	if member.Role != "owner" {
		writeError(w, http.StatusForbidden, "only the workspace owner can mint an act-for-creator agent token")
		return false
	}
	return true
}
