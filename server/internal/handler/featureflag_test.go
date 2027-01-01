package handler

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func withComposioMCPAppsFlag(t *testing.T, h *Handler, enabled bool) {
	withFeatureFlag(t, h, featureflags.ComposioMCPApps, enabled)
}

func withPluginsV1Flag(t *testing.T, h *Handler, enabled bool) {
	withFeatureFlag(t, h, featureflags.PluginsV1, enabled)
}

func withFeatureFlag(t *testing.T, h *Handler, key string, enabled bool) {
	t.Helper()
	provider := featureflag.NewStaticProvider()
	// M-1313: the 5 MMX flags flipped default-ON stay false for nil flag
	// services in tests. Keep them off when a test sets an unrelated flag so
	// toggling e.g. agent_role_type does not silently activate them.
	for _, mmxKey := range []string{
		featureflags.MmxContextSummary,
		featureflags.MmxSkillTieredLoading,
		featureflags.MmxThreads,
		featureflags.MmxRunScoring,
		featureflags.MmxOrchestratorWake,
	} {
		if mmxKey != key {
			provider.Set(mmxKey, featureflag.Rule{Default: false})
		}
	}
	provider.Set(key, featureflag.Rule{Default: enabled})
	flags := featureflag.NewService(provider)

	origHandlerFlags := h.FeatureFlags
	h.FeatureFlags = flags
	var origTaskFlags *featureflag.Service
	if h.TaskService != nil {
		origTaskFlags = h.TaskService.FeatureFlags
		h.TaskService.FeatureFlags = flags
	}
	t.Cleanup(func() {
		h.FeatureFlags = origHandlerFlags
		if h.TaskService != nil {
			h.TaskService.FeatureFlags = origTaskFlags
		}
	})
}
