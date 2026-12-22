package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
)

// M-1071: the catalog is a read-only surface gated by the same flag as the
// task-claim filter. Routes answer 404 while the flag is off, so clients treat
// the surface as absent instead of seeing a half-disabled API. Reads are
// member-visible: a skill's name and description are already visible to every
// workspace member through `multica skill list`.
func (h *Handler) RequireMmxSkillCatalog(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxSkillTieredLoadingEnabled, next)
}

// ListSkillCatalog answers GET /api/workspaces/{id}/mmx/skills/catalog?q=&label=&limit=.
func (h *Handler) ListSkillCatalog(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	limit := 8
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 50 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = n
	}
	entries, err := h.TaskService.ListSkillCatalog(r.Context(), ws,
		r.URL.Query().Get("q"), r.URL.Query().Get("label"), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list skill catalog")
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// GetSkillCatalogItem answers GET /api/workspaces/{id}/mmx/skills/catalog/{name}[?file=].
func (h *Handler) GetSkillCatalogItem(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.workspaceIDFromURL(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" {
		writeError(w, http.StatusBadRequest, "name required")
		return
	}
	data, err := h.TaskService.LoadSkillCatalog(r.Context(), ws, name, r.URL.Query().Get("file"))
	if errors.Is(err, service.ErrSkillCatalogNotFound) {
		writeError(w, http.StatusNotFound, "skill not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load skill")
		return
	}
	writeJSON(w, http.StatusOK, data)
}
