package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestAccessCommandsRegistered(t *testing.T) {
	var foundGrant, foundRevoke bool
	for _, c := range accessCmd.Commands() {
		if c.Name() == "grant" {
			foundGrant = true
		}
		if c.Name() == "revoke" {
			foundRevoke = true
		}
	}
	if !foundGrant || !foundRevoke {
		t.Fatalf("access subcommands registered: grant=%v revoke=%v", foundGrant, foundRevoke)
	}
}

func TestAccessGrantWrites0600FilesAndRevokeByHostResolvesAndCleansUp(t *testing.T) {
	t.Chdir(t.TempDir())
	var revokeBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/agent/access/grant":
			_, _ = w.Write([]byte(`{"host":"alpha.example.test","client_id":"cid-1","client_secret":"sec-1","expires_at":"2026-12-20T12:00:00Z","grant_id":"11111111-2222-3333-4444-555555555555"}`))
		case "/api/agent/access/revoke":
			if err := json.NewDecoder(r.Body).Decode(&revokeBody); err != nil {
				t.Errorf("decode revoke body: %v", err)
			}
			_, _ = w.Write([]byte(`{"revoked":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("MULTICA_TOKEN", "task-token")
	t.Setenv("MULTICA_SERVER_URL", srv.URL)

	cmd := &cobra.Command{Use: "access"}
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runAccessGrant(cmd, []string{"alpha.example.test"}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	headersPath, metaPath := accessGrantFilePaths("alpha.example.test")
	for _, p := range []string{headersPath, metaPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", p, info.Mode().Perm())
		}
	}
	content, err := os.ReadFile(headersPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "CF-Access-Client-Id: cid-1") || !strings.Contains(string(content), "CF-Access-Client-Secret: sec-1") {
		t.Fatalf("headers content = %q", content)
	}

	// Revoke by HOST: must resolve grant_id from the local .json, not send the host.
	if err := runAccessRevoke(cmd, []string{"alpha.example.test"}); err != nil {
		t.Fatalf("revoke by host: %v", err)
	}
	if revokeBody["grant_id"] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("revoke body = %v, want grant_id from local meta", revokeBody)
	}
	if _, ok := revokeBody["client_id"]; ok {
		t.Fatalf("revoke body must not send host as client_id: %v", revokeBody)
	}
	for _, p := range []string{headersPath, metaPath} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should be deleted after revoke (err=%v)", p, err)
		}
	}
	// Second revoke by host: no local record -> error before any request.
	revokeBody = nil
	if err := runAccessRevoke(cmd, []string{"alpha.example.test"}); err == nil {
		t.Fatal("revoke by host without local record should error")
	}
	if revokeBody != nil {
		t.Fatalf("no request should be sent, got body %v", revokeBody)
	}
	// Revoke by grant UUID still works without local files.
	if err := runAccessRevoke(cmd, []string{"22222222-3333-4444-5555-666666666666"}); err != nil {
		t.Fatalf("revoke by uuid: %v", err)
	}
	if revokeBody["grant_id"] != "22222222-3333-4444-5555-666666666666" {
		t.Fatalf("uuid revoke body = %v", revokeBody)
	}
	_ = filepath.Join
}

func TestAccessGrantUsesRespHostAndSanitizesRevokeOutput(t *testing.T) {
	t.Chdir(t.TempDir())
	var revokeBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/agent/access/grant":
			_, _ = w.Write([]byte(`{"host":"alpha.example.test","client_id":"cid-1","client_secret":"sec-1","expires_at":"2026-12-20T12:00:00Z","grant_id":"11111111-2222-3333-4444-555555555555"}`))
		case "/api/agent/access/revoke":
			if err := json.NewDecoder(r.Body).Decode(&revokeBody); err != nil {
				t.Errorf("decode revoke body: %v", err)
			}
			_, _ = w.Write([]byte(`{"revoked":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("MULTICA_TOKEN", "task-token")
	t.Setenv("MULTICA_SERVER_URL", srv.URL)

	cmd := &cobra.Command{Use: "access"}
	var out bytes.Buffer
	cmd.SetOut(&out)

	// Mixed-case input with a trailing dot: files must land under the
	// broker-normalized resp.Host, not the raw argument.
	if err := runAccessGrant(cmd, []string{"ALPHA.example.test."}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	headersPath, metaPath := accessGrantFilePaths("alpha.example.test")
	for _, p := range []string{headersPath, metaPath} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("expected grant file %s: %v", p, err)
		}
	}

	// Revoke error output must not echo raw control characters.
	err := runAccessRevoke(cmd, []string{"alpha.example.test\ninjected"})
	if err == nil {
		t.Fatal("revoke with unknown host should error")
	}
	if strings.Contains(err.Error(), "\n") {
		t.Fatalf("revoke error contains a raw newline: %q", err.Error())
	}

	// Revoke with different casing still resolves the local record.
	if err := runAccessRevoke(cmd, []string{"Alpha.Example.Test"}); err != nil {
		t.Fatalf("revoke by differently-cased host: %v", err)
	}
	if revokeBody["grant_id"] != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("revoke body = %v, want grant_id from local meta", revokeBody)
	}
	if !strings.Contains(out.String(), "revoked Alpha.Example.Test\n") {
		t.Fatalf("revoke output = %q", out.String())
	}
}
