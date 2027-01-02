package handler

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-965 (S3): off-state for mmx_session_policy. When the module is off,
// session_policy writes are ignored on agent/runtime updates and
// EffectiveSessionPolicy is omitted at claim time (see agent.go and
// daemon.go claim path, gated on mmxSessionPolicyEnabled).
func TestMmxSessionPolicyOffState(t *testing.T) {
	ctx := context.Background()
	// nil service => default on.
	if !(&Handler{}).mmxSessionPolicyEnabled(ctx) {
		t.Fatal("nil service: want true")
	}
	provider := featureflag.NewStaticProvider()
	h := &Handler{FeatureFlags: featureflag.NewService(provider)}
	// unset => default on.
	if !h.mmxSessionPolicyEnabled(ctx) {
		t.Fatal("unset: want true")
	}
	// explicitly off => false (writes ignored, EffectiveSessionPolicy omitted).
	provider.Set(featureflags.MmxSessionPolicy, featureflag.Rule{Default: false})
	if h.mmxSessionPolicyEnabled(ctx) {
		t.Fatal("off: want false")
	}
	// explicitly on => true.
	provider.Set(featureflags.MmxSessionPolicy, featureflag.Rule{Default: true})
	if !h.mmxSessionPolicyEnabled(ctx) {
		t.Fatal("on: want true")
	}
}
