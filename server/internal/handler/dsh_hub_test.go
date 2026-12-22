package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/pkg/dshhub"
)

func TestReadDshEventsUsesHubWhenConfigured(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": "session-1",
			"events": []map[string]any{
				{"type": "assistant/message", "seq": 4, "time": 999, "data": map[string]any{}},
			},
		})
	}))
	defer server.Close()

	h := &Handler{
		dshHub:          dshhub.New(server.URL, "token"),
		dshSessionStore: t.TempDir(), // must not be read while a hub is configured
	}
	events, err := h.readDshEvents(context.Background(), "session-1", "/some/workdir")
	if err != nil {
		t.Fatalf("readDshEvents: %v", err)
	}
	if len(events) != 1 || events[0].Seq != 4 {
		t.Fatalf("events = %+v", events)
	}
	if gotPath != "/multica/session-hub/sessions/session-1/events" {
		t.Fatalf("path = %q", gotPath)
	}
	if !h.dshTranscriptExternal() {
		t.Fatal("configured hub must count as an external transcript source")
	}
}

func TestReadDshEventsWithoutHubUsesLegacyStore(t *testing.T) {
	h := &Handler{}
	if h.dshTranscriptExternal() {
		t.Fatal("no hub and no store must not be external")
	}
	if _, err := h.readDshEvents(context.Background(), "session-1", ""); err == nil {
		t.Fatal("expected unavailable transcript with no sources configured")
	}
}
