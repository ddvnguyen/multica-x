package handler

import (
	"net/http"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

// RequireMmxRunScoring gates the mmx_run_scoring routes.
func (h *Handler) RequireMmxRunScoring(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxRunScoringEnabled, next)
}
