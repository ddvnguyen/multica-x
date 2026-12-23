package moctmcp

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func httpPost(t *testing.T, h http.Handler, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPInitializeAndList(t *testing.T) {
	h := New(nil, Scope{}, slog.New(slog.NewTextHandler(io.Discard, nil))).HTTPHandler()
	rec := httpPost(t, h, `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"moct"`) {
		t.Fatalf("initialize: %d %s", rec.Code, rec.Body)
	}
	rec = httpPost(t, h, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "memory_search") {
		t.Fatalf("tools/list: %d %s", rec.Code, rec.Body)
	}
}

func TestHTTPNotificationIs202(t *testing.T) {
	h := New(nil, Scope{}, nil).HTTPHandler()
	rec := httpPost(t, h, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestHTTPToolCallWithoutIdentityIsRefused(t *testing.T) {
	called := false
	client := testClient(t, func(http.ResponseWriter, *http.Request) { called = true })
	h := New(client, Scope{}, nil).HTTPHandler()
	rec := httpPost(t, h, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_search","arguments":{}}}`,
		map[string]string{HeaderWorkspace: testWorkspaceRef})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), HeaderExpert) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if called {
		t.Fatal("backend was reached without full identity")
	}
}

func TestHTTPScopeComesFromHeadersNotServer(t *testing.T) {
	var gotQuery string
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[]}`)
	})
	// Server-level scope is a different expert; the header must win.
	h := New(client, Scope{WorkspaceRef: "multica:ws:other", ExpertRef: "multica:agent:other"}, nil).HTTPHandler()
	rec := httpPost(t, h, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_search","arguments":{"q":"x"}}}`,
		map[string]string{HeaderWorkspace: testWorkspaceRef, HeaderExpert: testExpertRef, HeaderTask: testTaskRef})
	if rec.Code != 200 {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(gotQuery, "11111111-1111-4111-8111-111111111111") && !strings.Contains(gotQuery, "multica%3Aws%3A1111") {
		t.Fatalf("backend query lacks header workspace: %q", gotQuery)
	}
	if strings.Contains(gotQuery, "other") {
		t.Fatalf("server-level scope leaked: %q", gotQuery)
	}
}

func TestHTTPGetNotAllowed(t *testing.T) {
	h := New(nil, Scope{}, nil).HTTPHandler()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("got %d", rec.Code)
	}
}
