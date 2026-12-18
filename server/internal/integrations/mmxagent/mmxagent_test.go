package mmxagent

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/integrations/githubapp"
)

func testPrivateKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b := x509.MarshalPKCS1PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: b}))
}

func TestNewClientFromEnv_Unconfigured(t *testing.T) {
	t.Setenv(EnvAppID, "")
	t.Setenv(EnvAppPrivateKey, "")
	c, err := NewClientFromEnv()
	if err != nil {
		t.Fatalf("expected nil err, got %v", err)
	}
	if c != nil {
		t.Fatalf("expected nil client")
	}
}

func TestNewClientFromEnv_Partial(t *testing.T) {
	t.Setenv(EnvAppID, "123")
	t.Setenv(EnvAppPrivateKey, "")
	c, err := NewClientFromEnv()
	if c != nil {
		t.Fatalf("expected nil client")
	}
	if err == nil {
		t.Fatalf("expected error")
	}
}

func TestNewClientFromEnv_MalformedKey(t *testing.T) {
	t.Setenv(EnvAppID, "123")
	t.Setenv(EnvAppPrivateKey, "not-a-key")
	c, err := NewClientFromEnv()
	if c != nil {
		t.Fatalf("expected nil client")
	}
	if err == nil {
		t.Fatalf("expected error")
	}
}

func TestMintForRepos_DisabledClient(t *testing.T) {
	var c *Client
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if err == nil {
		t.Fatalf("expected error")
	}
}

func TestMintForRepos_ExactReposAndPermissions(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":42}`))
			return
		}
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/access_tokens") {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &gotBody)
			w.Header().Set("Content-Type", "application/json")
			resp := map[string]any{
				"token":        "ghs_testtoken",
				"expires_at":   "2099-01-01T00:00:00Z",
				"permissions":  TokenPermissions,
				"repositories": []map[string]any{{"name": "repo", "owner": map[string]string{"login": "octo"}}},
			}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c, err := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, Slug: "mmx-agent", HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	if tok.Token != "ghs_testtoken" {
		t.Fatalf("token mismatch: %s", tok.Token)
	}
	repos, _ := gotBody["repositories"].([]any)
	if len(repos) != 1 || repos[0] != "repo" {
		t.Fatalf("repos mismatch: %#v", gotBody["repositories"])
	}
	perms, _ := gotBody["permissions"].(map[string]any)
	if len(perms) != len(TokenPermissions) {
		t.Fatalf("permissions count mismatch")
	}
	for k, v := range TokenPermissions {
		if perms[k] != v {
			t.Fatalf("permission %s mismatch: %v vs %v", k, perms[k], v)
		}
	}
	if len(tok.Repositories) != 1 || tok.Repositories[0].Owner != "octo" || tok.Repositories[0].Name != "repo" {
		t.Fatalf("granted repos mismatch: %#v", tok.Repositories)
	}
}

func TestMintForRepos_NotInstalled404(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c, _ := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if !errors.Is(err, githubapp.ErrNotInstalled) && !strings.Contains(err.Error(), githubapp.ErrNotInstalled.Error()) {
		t.Fatalf("expected ErrNotInstalled, got %v", err)
	}
}

func TestMintForRepos_UnrequestedRepoRefused(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"token":        "ghs_testtoken",
			"expires_at":   "2099-01-01T00:00:00Z",
			"permissions":  TokenPermissions,
			"repositories": []map[string]any{
				{"name": "other", "owner": map[string]string{"login": "octo"}},
			},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	c, _ := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if err == nil || !strings.Contains(err.Error(), "unrequested repository") {
		t.Fatalf("expected unrequested repo refusal, got %v", err)
	}
}

func TestMintForRepos_OtherOwnerRefused(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"token":        "ghs_testtoken",
			"expires_at":   "2099-01-01T00:00:00Z",
			"permissions":  TokenPermissions,
			"repositories": []map[string]any{{"name": "repo", "owner": map[string]string{"login": "someone-else"}}},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	c, _ := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if err == nil || !strings.Contains(err.Error(), "owner mismatch") {
		t.Fatalf("expected owner mismatch, got %v", err)
	}
}

func TestMintForRepos_PermissionsNotGranted(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		json.NewEncoder(w).Encode(map[string]string{"message": "The permissions requested are not granted by this installation."})
	}))
	defer srv.Close()
	c, _ := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	if !errors.Is(err, githubapp.ErrPermissionsNotGranted) && !strings.Contains(err.Error(), githubapp.ErrPermissionsNotGranted.Error()) {
		t.Fatalf("expected ErrPermissionsNotGranted, got %v", err)
	}
}

func TestMintForRepos_RateLimited(t *testing.T) {
	pemKey := testPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.WriteHeader(http.StatusForbidden)
		json.NewEncoder(w).Encode(map[string]string{"message": "rate limit exceeded"})
	}))
	defer srv.Close()
	c, _ := NewClient(Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	_, err := c.MintForRepos(t.Context(), "octo", []string{"repo"})
	var rl *githubapp.RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("expected RateLimitError, got %v", err)
	}
}

var _ = fmt.Sprintf
var _ = os.Getenv
