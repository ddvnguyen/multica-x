package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-1062 / M-1313: /api/config must publish mmx_threads (true by default when
// a flag service is wired, false when explicitly disabled or when flags is nil
// in test harnesses) so the frontend WorkPanel row gates cleanly.
func TestGetConfigExposesMmxThreadsFlag(t *testing.T) {
	fetch := func(t *testing.T, h *Handler) AppConfig {
		t.Helper()
		w := httptest.NewRecorder()
		h.GetConfig(w, httptest.NewRequest(http.MethodGet, "/api/config", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GetConfig: expected 200, got %d: %s", w.Code, w.Body.String())
		}
		var cfg AppConfig
		if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
			t.Fatalf("decode config: %v", err)
		}
		return cfg
	}

	nilFlags := &Handler{}
	if got, published := fetch(t, nilFlags).FeatureFlags[featureflags.MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published with nil flags")
	} else if got {
		t.Fatal("mmx_threads: want false with nil flags, got true")
	}

	unset := &Handler{FeatureFlags: featureflag.NewService(featureflag.NewStaticProvider())}
	if got, published := fetch(t, unset).FeatureFlags[featureflags.MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published by default")
	} else if !got {
		t.Fatal("mmx_threads: want true by default, got false")
	}

	off := &Handler{}
	withFeatureFlag(t, off, featureflags.MmxThreads, false)
	if got, published := fetch(t, off).FeatureFlags[featureflags.MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published when disabled")
	} else if got {
		t.Fatal("mmx_threads: want false when FF_MMX_THREADS=false, got true")
	}
}
