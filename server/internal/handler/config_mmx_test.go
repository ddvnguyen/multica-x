package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
)

// M-1062: /api/config must publish mmx_threads (false by default,
// true when the flag is enabled) so the frontend WorkPanel row can
// gate on useFeatureEnabled("mmx_threads") instead of failing closed
// on absence.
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

	off := &Handler{}
	if got, published := fetch(t, off).FeatureFlags[featureflags.MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published by default")
	} else if got {
		t.Fatal("mmx_threads: want false by default, got true")
	}

	on := &Handler{}
	withFeatureFlag(t, on, featureflags.MmxThreads, true)
	if got, published := fetch(t, on).FeatureFlags[featureflags.MmxThreads]; !published {
		t.Fatal("mmx_threads: must be published when enabled")
	} else if !got {
		t.Fatal("mmx_threads: want true when FF_MMX_THREADS=true, got false")
	}
}
