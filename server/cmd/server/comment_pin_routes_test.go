package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/realtime"
)

// TestCommentPinRoutesRegistered guards the v0.15.0 pinned-comment endpoints.
// The upstream merge dropped their route registrations while keeping the
// handlers, so pin/unpin 404ed from the issue UI.
func TestCommentPinRoutesRegistered(t *testing.T) {
	router := NewRouter(nil, realtime.NewHub(), events.New(), analytics.NoopClient{}, nil)
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/comments/00000000-0000-0000-0000-000000000001/pin"},
		{http.MethodDelete, "/api/comments/00000000-0000-0000-0000-000000000001/pin"},
		{http.MethodGet, "/api/issues/00000000-0000-0000-0000-000000000001/pinned-comments"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401 (registered route behind auth), body=%s",
				tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}
