package daemon

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareAgentGitHubIdentity_MintsAndWritesFiles(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"login": "mmx-agent[bot]",
			"email": "123+mmx-agent[bot]@users.noreply.github.com",
			"tokens": []map[string]any{{
				"owner":      "octo",
				"repos":      []string{"repo"},
				"token":      "ghs_testtoken",
				"expires_at": "2099-01-01T00:00:00Z",
			}},
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	d := &Daemon{client: client, logger: slog.Default()}
	tempDir := t.TempDir()
	id, env, err := d.prepareAgentGitHubIdentity(t.Context(), Task{ID: "task-123"}, "mat_token", "Builder", tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		t.Fatal("expected identity")
	}
	defer id.Close()
	if env["GH_CONFIG_DIR"] == "" || env["GIT_CONFIG_GLOBAL"] == "" {
		t.Fatalf("missing env: %#v", env)
	}
	hostsPath := filepath.Join(tempDir, "agent-github", "gh-config", "hosts.yml")
	raw, err := os.ReadFile(hostsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "ghs_testtoken") {
		t.Fatalf("hosts.yml missing token: %s", raw)
	}
	gitConfig, err := os.ReadFile(env["GIT_CONFIG_GLOBAL"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gitConfig), "Builder (mmx)") {
		t.Fatalf("gitconfig missing author: %s", gitConfig)
	}
	if env["GIT_AUTHOR_NAME"] != "Builder (mmx)" || env["GIT_COMMITTER_NAME"] != "Builder (mmx)" {
		t.Fatalf("missing git identity env: %#v", env)
	}
	if env["GIT_AUTHOR_EMAIL"] == "" || env["GIT_COMMITTER_EMAIL"] == "" {
		t.Fatalf("missing git identity email: %#v", env)
	}
	hookPath := filepath.Join(tempDir, "agent-github", "git-hooks", "prepare-commit-msg")
	hook, err := os.ReadFile(hookPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(hook), "Run-Id: task-123") {
		t.Fatalf("hook missing run-id: %s", hook)
	}
}

func TestPrepareAgentGitHubIdentity_BrokerDown_NoHostsFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	srv.Close() // broker down
	client := NewClient(srv.URL)
	d := &Daemon{client: client, logger: slog.Default()}
	tempDir := t.TempDir()
	id, env, err := d.prepareAgentGitHubIdentity(t.Context(), Task{ID: "task-456"}, "mat_token", "Builder", tempDir)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		t.Fatal("expected identity")
	}
	defer id.Close()
	if env["GH_CONFIG_DIR"] == "" || env["GIT_CONFIG_GLOBAL"] == "" {
		t.Fatalf("missing env: %#v", env)
	}
	hostsPath := filepath.Join(tempDir, "agent-github", "gh-config", "hosts.yml")
	if _, err := os.Stat(hostsPath); !os.IsNotExist(err) {
		t.Fatalf("hosts.yml should not exist when broker down, stat err=%v", err)
	}
	if env["GIT_AUTHOR_NAME"] != "Builder (mmx)" || env["GIT_COMMITTER_NAME"] != "Builder (mmx)" {
		t.Fatalf("missing git identity env when broker down: %#v", env)
	}
}
