package dshhub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestReadTranscriptSendsBearerTokenAndDecodesEvents(t *testing.T) {
	var gotPath, gotAuth, gotAccept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAccept = r.Header.Get("Accept")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": "abc-123",
			"events": []map[string]any{
				{"type": "assistant/message", "seq": 1, "time": 1000, "data": map[string]any{"a": 1}},
				{"type": "tool/call", "seq": 2, "time": 2000, "data": map[string]any{"b": 2}},
			},
		})
	}))
	defer server.Close()

	client := New(server.URL+"/", "hub-token")
	events, err := client.ReadTranscript(context.Background(), "abc-123")
	if err != nil {
		t.Fatalf("ReadTranscript: %v", err)
	}
	if gotPath != "/multica/session-hub/sessions/abc-123/events" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer hub-token" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotAccept != "application/json" {
		t.Fatalf("Accept = %q", gotAccept)
	}
	if len(events) != 2 || events[0].Seq != 1 || events[1].Type != "tool/call" {
		t.Fatalf("events = %+v", events)
	}
	if !json.Valid(events[0].Data) {
		t.Fatalf("event data not valid JSON: %s", events[0].Data)
	}
}

func TestReadTranscriptMapsNotFoundToErrNoSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer server.Close()

	_, err := New(server.URL, "token").ReadTranscript(context.Background(), "missing")
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("expected ErrNoSession, got %v", err)
	}
}

func TestReadTranscriptRejectsInvalidSessionIDBeforeRequest(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	_, err := New(server.URL, "token").ReadTranscript(context.Background(), "../etc/passwd")
	if err == nil {
		t.Fatal("expected error for traversal id")
	}
	if called {
		t.Fatal("server was called for an invalid session id")
	}
}

func TestNewDisabledWithoutBaseURL(t *testing.T) {
	if New("  ", "token") != nil {
		t.Fatal("blank base URL must disable the client")
	}
	if _, err := (*Client)(nil).ReadTranscript(context.Background(), "abc"); err == nil {
		t.Fatal("nil client must report no session")
	}
}

func TestReadTranscriptPagesUntilShortPage(t *testing.T) {
	const pageSize = 2000
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit != pageSize {
			t.Fatalf("limit = %d, want %d", limit, pageSize)
		}
		n := 0
		if offset == 0 {
			n = pageSize
		} else {
			n = 3
		}
		events := make([]map[string]any, n)
		for i := 0; i < n; i++ {
			events[i] = map[string]any{
				"type": "assistant/message",
				"seq":  offset + i + 1,
				"time": 1000 + offset + i,
				"data": map[string]any{"i": offset + i},
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": "paged",
			"events":     events,
		})
	}))
	defer server.Close()

	client := New(server.URL, "token")
	events, err := client.ReadTranscript(context.Background(), "paged")
	if err != nil {
		t.Fatalf("ReadTranscript: %v", err)
	}
	if len(events) != pageSize+3 {
		t.Fatalf("events = %d, want %d", len(events), pageSize+3)
	}
	if events[0].Seq != 1 || events[pageSize].Seq != pageSize+1 || events[pageSize+2].Seq != pageSize+3 {
		t.Fatalf("seqs wrong: first=%d mid=%d last=%d", events[0].Seq, events[pageSize].Seq, events[pageSize+2].Seq)
	}
	if requests != 2 {
		t.Fatalf("requests = %d, want 2", requests)
	}
}
