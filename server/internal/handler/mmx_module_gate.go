package handler

import (
	"context"
	"net/http"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// MMX module switches (M-965, S3 part 2): when a module flag is off, its
// routes answer 404 so clients treat the surface as absent (upstream
// behavior) instead of seeing a half-disabled API. Data and schema are
// untouched. Flags default on, and a nil flag service defaults on, so
// existing deployments and tests that never wire FeatureFlags keep the
// current behavior.

func (h *Handler) mmxModuleGate(enabled func(context.Context, *featureflag.Service) bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !enabled(r.Context(), h.FeatureFlags) {
			writeError(w, http.StatusNotFound, "module disabled")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequireMmxTiers gates the model-tier routes (mmx_tiers, incl. auto-tier).
func (h *Handler) RequireMmxTiers(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxTiersEnabled, next)
}

// RequireMmxAskPlan gates the ask/plan routes (mmx_ask_plan): task ask/plan
// submission, plan sections/verdict/comments, question cards, and the
// issue ask-plan read.
func (h *Handler) RequireMmxAskPlan(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxAskPlanEnabled, next)
}

// RequireMmxDecisions gates the decision routes (mmx_decisions): the
// workspace decision queue/detail and the per-issue decision
// records/responses.
func (h *Handler) RequireMmxDecisions(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxDecisionsEnabled, next)
}

// RequireMmxSessionPolicy gates the session-policy surface
// (mmx_session_policy). Session policy has no dedicated route — it is
// written through agent/runtime updates and enforced at claim time — so
// this middleware exists for any future dedicated route, while the
// off-state dispatch fallback lives in the write/claim paths that call
// mmxSessionPolicyEnabled.
func (h *Handler) RequireMmxSessionPolicy(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxSessionPolicyEnabled, next)
}

func (h *Handler) mmxSessionPolicyEnabled(ctx context.Context) bool {
	return featureflags.MmxSessionPolicyEnabled(ctx, h.FeatureFlags)
}

// RequireMmxRunScoring gates the mmx_run_scoring routes.
func (h *Handler) RequireMmxRunScoring(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxRunScoringEnabled, next)
}

// RequireMmxOrchestratorWake gates the batched Orchestrator wake routes
// (mmx_orchestrator_wake, M-1208). Defaults OFF during canary.
func (h *Handler) RequireMmxOrchestratorWake(next http.Handler) http.Handler {
	return h.mmxModuleGate(featureflags.MmxOrchestratorWakeEnabled, next)
}

func (h *Handler) mmxOrchestratorWakeEnabled(ctx context.Context) bool {
	return featureflags.MmxOrchestratorWakeEnabled(ctx, h.FeatureFlags)
}
