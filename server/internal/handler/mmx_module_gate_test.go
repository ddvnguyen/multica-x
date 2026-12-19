package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-965 (S3 part 2): off-state route gating. Each MMX module gate must
// answer 404 when its flag is explicitly off, and pass through when the
// flag is unset (default on), on, or the service is nil.

func TestMmxModuleGatesOffState404(t *testing.T) {
	cases := []struct {
		name string
		key  string
		gate func(h *Handler, next http.Handler) http.Handler
	}{
		{"mmx_tiers", featureflags.MmxTiers, (*Handler).RequireMmxTiers},
		{"mmx_session_policy", featureflags.MmxSessionPolicy, (*Handler).RequireMmxSessionPolicy},
		{"mmx_ask_plan", featureflags.MmxAskPlan, (*Handler).RequireMmxAskPlan},
		{"mmx_decisions", featureflags.MmxDecisions, (*Handler).RequireMmxDecisions},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })

			serve := func(h *Handler) int {
				called = false
				rec := httptest.NewRecorder()
				c.gate(h, next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
				return rec.Code
			}

			// nil service => default on, passes through.
			if code := serve(&Handler{}); code != http.StatusOK || !called {
				t.Fatalf("nil service: code=%d called=%v, want 200/true", code, called)
			}
			provider := featureflag.NewStaticProvider()
			h := &Handler{FeatureFlags: featureflag.NewService(provider)}
			// unset => default on.
			if code := serve(h); code != http.StatusOK || !called {
				t.Fatalf("unset: code=%d called=%v, want 200/true", code, called)
			}
			// explicitly off => 404, next not called.
			provider.Set(c.key, featureflag.Rule{Default: false})
			if code := serve(h); code != http.StatusNotFound || called {
				t.Fatalf("off: code=%d called=%v, want 404/false", code, called)
			}
			// explicitly on => passes through.
			provider.Set(c.key, featureflag.Rule{Default: true})
			if code := serve(h); code != http.StatusOK || !called {
				t.Fatalf("on: code=%d called=%v, want 200/true", code, called)
			}
		})
	}
}
