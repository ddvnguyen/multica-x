package cloudflareaccess

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientCreateAndDeleteAgainstFakeAPI(t *testing.T) {
	var gotAuth, gotCreatePath, gotDeletePath string
	var createBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			gotCreatePath = r.URL.Path
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			createBody = string(buf[:n])
			_, _ = w.Write([]byte(`{"success":true,"result":{"id":"tok-1","client_id":"cid-1","client_secret":"sec-1","expires_at":"2026-12-20T12:00:00Z"}}`))
			return
		}
		gotDeletePath = r.URL.Path
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()

	client, err := NewClient(Config{APIToken: "token-123", AccountID: "acct-1", APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if !client.Enabled() {
		t.Fatal("client should be enabled")
	}
	tok, err := client.CreateServiceToken(context.Background(), "agent-test-alpha.example.test", "1h")
	if err != nil {
		t.Fatalf("CreateServiceToken: %v", err)
	}
	if tok.ID != "tok-1" || tok.ClientID != "cid-1" || tok.Secret != "sec-1" {
		t.Fatalf("token = %+v", tok)
	}
	if gotAuth != "Bearer token-123" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotCreatePath != "/accounts/acct-1/access/service_tokens" {
		t.Fatalf("create path = %q", gotCreatePath)
	}
	if !strings.Contains(createBody, "agent-test-alpha.example.test") || !strings.Contains(createBody, `"duration":"1h"`) {
		t.Fatalf("create body = %s", createBody)
	}
	if err := client.DeleteServiceToken(context.Background(), "tok-1"); err != nil {
		t.Fatalf("DeleteServiceToken: %v", err)
	}
	if gotDeletePath != "/accounts/acct-1/access/service_tokens/tok-1" {
		t.Fatalf("delete path = %q", gotDeletePath)
	}
}

func TestClientDelete404IsSuccessAnd500IsError(t *testing.T) {
	code := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
	}))
	defer srv.Close()
	client, err := NewClient(Config{APIToken: "t", AccountID: "a", APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.DeleteServiceToken(context.Background(), "gone"); err != nil {
		t.Fatalf("404 delete should be success: %v", err)
	}
	code = http.StatusInternalServerError
	if err := client.DeleteServiceToken(context.Background(), "tok-1"); err == nil {
		t.Fatal("500 delete should error")
	}
}

func TestClientCreateFailureModes(t *testing.T) {
	code := http.StatusInternalServerError
	body := `{"success":false,"errors":[{"message":"boom"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client, err := NewClient(Config{APIToken: "t", AccountID: "a", APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateServiceToken(context.Background(), "n", "1h"); err == nil {
		t.Fatal("500 create should error")
	}
	code = http.StatusOK
	body = `{"success":true,"result":{"id":"x","client_id":"y"}}` // missing secret
	if _, err := client.CreateServiceToken(context.Background(), "n", "1h"); err == nil {
		t.Fatal("create without secret should error")
	}
	if _, err := NewClient(Config{APIToken: "", AccountID: "a"}); err == nil {
		t.Fatal("NewClient without token should error")
	}
	if _, err := NewClient(Config{APIToken: "t", AccountID: ""}); err == nil {
		t.Fatal("NewClient without account should error")
	}
}
