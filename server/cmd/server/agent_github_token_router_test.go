package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/multica-ai/multica/server/internal/analytics"
	"github.com/multica-ai/multica/server/internal/auth"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/integrations/mmxagent"
	"github.com/multica-ai/multica/server/internal/realtime"
)

type ghTaskFixture struct {
	TaskToken string
	TaskID    string
	AgentID   string
	IssueID   string
	ProjectID string
}

func newGitHubTaskFixture(t *testing.T, repoURLs ...string) ghTaskFixture {
	t.Helper()
	ctx := t.Context()
	var projectID string
	if err := testPool.QueryRow(ctx, `INSERT INTO project (workspace_id, title, status, priority) VALUES ($1,$2,'planned','none') RETURNING id`, testWorkspaceID, "gh-test-project-"+uuid.NewString()).Scan(&projectID); err != nil {
		t.Fatal(err)
	}
	if len(repoURLs) == 0 {
		repoURLs = []string{"https://github.com/octo/repo"}
	}
	for i, repoURL := range repoURLs {
		if _, err := testPool.Exec(ctx, `INSERT INTO project_resource (project_id, workspace_id, resource_type, resource_ref, position) VALUES ($1,$2,'github_repo',$3::jsonb,$4)`, projectID, testWorkspaceID, fmt.Sprintf(`{"url":"%s"}`, repoURL), i); err != nil {
			t.Fatal(err)
		}
	}
	var issueID string
	if err := testPool.QueryRow(ctx, `INSERT INTO issue (workspace_id, title, status, priority, creator_type, creator_id, number, project_id) VALUES ($1,$2,'todo','none','member',$3,(SELECT COALESCE(MAX(number),0)+1 FROM issue WHERE workspace_id=$1),$4) RETURNING id`, testWorkspaceID, "gh test issue", testUserID, projectID).Scan(&issueID); err != nil {
		t.Fatal(err)
	}
	var runtimeID string
	if err := testPool.QueryRow(ctx, `INSERT INTO agent_runtime (workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, owner_id, last_seen_at, visibility) VALUES ($1,NULL,$2,'cloud','integration_test_runtime','online','',$3::jsonb,$4,now(),'private') RETURNING id`, testWorkspaceID, "gh runtime", "{}", testUserID).Scan(&runtimeID); err != nil {
		t.Fatal(err)
	}
	var agentID string
	if err := testPool.QueryRow(ctx, `INSERT INTO agent (workspace_id, name, description, runtime_mode, runtime_config, runtime_id, visibility, max_concurrent_tasks, owner_id) VALUES ($1,$2,'','cloud','{}'::jsonb,$3,'workspace',1,$4) RETURNING id`, testWorkspaceID, "gh agent "+uuid.NewString(), runtimeID, testUserID).Scan(&agentID); err != nil {
		t.Fatal(err)
	}
	var taskID string
	if err := testPool.QueryRow(ctx, `INSERT INTO agent_task_queue (agent_id, issue_id, status, runtime_id) VALUES ($1,$2,'running',$3) RETURNING id`, agentID, issueID, runtimeID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	token := "mat_" + uuid.NewString()
	if _, err := testPool.Exec(ctx, `INSERT INTO task_token (token_hash, task_id, agent_id, workspace_id, user_id, expires_at) VALUES ($1,$2,$3,$4,$5, now()+interval '1 hour')`, auth.HashToken(token), taskID, agentID, testWorkspaceID, testUserID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testPool.Exec(t.Context(), `DELETE FROM task_token WHERE task_id=$1`, taskID)
		testPool.Exec(t.Context(), `DELETE FROM agent_task_queue WHERE id=$1`, taskID)
		testPool.Exec(t.Context(), `DELETE FROM agent WHERE id=$1`, agentID)
		testPool.Exec(t.Context(), `DELETE FROM agent_runtime WHERE id=$1`, runtimeID)
		testPool.Exec(t.Context(), `DELETE FROM issue WHERE id=$1`, issueID)
		testPool.Exec(t.Context(), `DELETE FROM project_resource WHERE project_id=$1`, projectID)
		testPool.Exec(t.Context(), `DELETE FROM project WHERE id=$1`, projectID)
	})
	return ghTaskFixture{TaskToken: token, TaskID: taskID, AgentID: agentID, IssueID: issueID, ProjectID: projectID}
}

func newTestRouterWithMMXAgent(t *testing.T, client *mmxagent.Client) (http.Handler, *handler.Handler) {
	t.Helper()
	hub := realtime.NewHub()
	go hub.Run()
	router, h := NewRouterWithOptions(testPool, hub, events.New(), analytics.NoopClient{}, nil, RouterOptions{})
	h.MMXAgent = client
	return router, h
}

func mintTestPrivateKeyPEM(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	b := x509.MarshalPKCS1PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: b}))
}

func TestAgentGitHubToken_MemberPAT_Returns403TaskTokenRequired(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	router, _ := newTestRouterWithMMXAgent(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	json.NewDecoder(rec.Body).Decode(&body)
	if body["code"] != "task_token_required" {
		t.Fatalf("expected task_token_required, got %#v", body)
	}
}

func TestAgentGitHubToken_RepoOutsideProject_Returns403AndRefusedAudit(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t)
	router, _ := newTestRouterWithMMXAgent(t, nil)
	body := map[string]any{"repo_urls": []string{"https://github.com/other/notallowed"}}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["code"] != "repo_not_in_project" {
		t.Fatalf("expected repo_not_in_project, got %#v", resp)
	}
	var n int
	testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_github_token_audit WHERE task_id=$1 AND outcome='refused'`, fx.TaskID).Scan(&n)
	if n != 1 {
		t.Fatalf("expected 1 refused audit row, got %d", n)
	}
}

func TestAgentGitHubToken_HappyPath_WritesMintedAudit(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t)
	pemKey := mintTestPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"token":        "ghs_testtoken",
			"expires_at":   "2099-01-01T00:00:00Z",
			"permissions":  mmxagent.TokenPermissions,
			"repositories": []map[string]any{{"name": "repo", "owner": map[string]string{"login": "octo"}}},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	client, err := mmxagent.NewClient(mmxagent.Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouterWithMMXAgent(t, client)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var n int
	testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_github_token_audit WHERE task_id=$1 AND outcome='minted'`, fx.TaskID).Scan(&n)
	if n != 1 {
		t.Fatalf("expected 1 minted audit row, got %d", n)
	}
}

func TestAgentGitHubToken_Unconfigured_Returns503AndFailedAudit(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t)
	router, _ := newTestRouterWithMMXAgent(t, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
	}
	var n int
	testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_github_token_audit WHERE task_id=$1 AND outcome='failed'`, fx.TaskID).Scan(&n)
	if n != 1 {
		t.Fatalf("expected 1 failed audit row, got %d", n)
	}
}

func TestAgentGitHubToken_MixedRepos_SkipsUninstalledAndMints(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t,
		"https://github.com/octo/repo",
		"https://github.com/octo/repo2",
		"https://github.com/octo/repo3",
	)
	pemKey := mintTestPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if r.URL.Path == "/repos/octo/repo3/installation" {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"token":       "ghs_testtoken",
			"expires_at":  "2099-01-01T00:00:00Z",
			"permissions": mmxagent.TokenPermissions,
			"repositories": []map[string]any{
				{"name": "repo", "owner": map[string]string{"login": "octo"}},
				{"name": "repo2", "owner": map[string]string{"login": "octo"}},
			},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	client, err := mmxagent.NewClient(mmxagent.Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouterWithMMXAgent(t, client)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Tokens []struct {
			Owner string   `json:"owner"`
			Repos []string `json:"repos"`
			Token string   `json:"token"`
		} `json:"tokens"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Tokens) != 1 {
		t.Fatalf("expected 1 token group, got %d: %s", len(resp.Tokens), rec.Body.String())
	}
	got := map[string]bool{}
	for _, repo := range resp.Tokens[0].Repos {
		got[repo] = true
	}
	if !got["repo"] || !got["repo2"] || got["repo3"] {
		t.Fatalf("expected repos [repo repo2] (repo3 skipped), got %v", resp.Tokens[0].Repos)
	}
	var n int
	testPool.QueryRow(t.Context(), `SELECT count(*) FROM agent_github_token_audit WHERE task_id=$1 AND outcome='minted'`, fx.TaskID).Scan(&n)
	if n != 1 {
		t.Fatalf("expected 1 minted audit row, got %d", n)
	}
}

func TestAgentGitHubToken_AllReposUninstalled_Returns403AppNotInstalled(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t, "https://github.com/octo/repo")
	pemKey := mintTestPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation") {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		w.Write([]byte(`{"id":42}`))
	}))
	defer srv.Close()
	client, err := mmxagent.NewClient(mmxagent.Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouterWithMMXAgent(t, client)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(nil))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["code"] != "app_not_installed" {
		t.Fatalf("expected app_not_installed, got %#v", resp)
	}
	var reason string
	testPool.QueryRow(t.Context(), `SELECT reason FROM agent_github_token_audit WHERE task_id=$1 AND outcome='failed'`, fx.TaskID).Scan(&reason)
	if !strings.HasPrefix(reason, "app_not_installed: ") {
		t.Fatalf("expected failed audit row with app_not_installed reason, got %q", reason)
	}
}

func TestAgentGitHubToken_ExplicitUninstalledRepo_Returns403AppNotInstalled(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	fx := newGitHubTaskFixture(t,
		"https://github.com/octo/repo",
		"https://github.com/octo/uninstalled",
	)
	pemKey := mintTestPrivateKeyPEM(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if r.URL.Path == "/repos/octo/uninstalled/installation" {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			w.Write([]byte(`{"id":42}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"token":        "ghs_testtoken",
			"expires_at":   "2099-01-01T00:00:00Z",
			"permissions":  mmxagent.TokenPermissions,
			"repositories": []map[string]any{{"name": "repo", "owner": map[string]string{"login": "octo"}}},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	client, err := mmxagent.NewClient(mmxagent.Config{AppID: "123", PrivateKey: pemKey, APIBase: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouterWithMMXAgent(t, client)
	body := map[string]any{"repo_urls": []string{"https://github.com/octo/uninstalled"}}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/agent/github/token", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+fx.TaskToken)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp["code"] != "app_not_installed" {
		t.Fatalf("expected app_not_installed, got %#v", resp)
	}
	var reason string
	testPool.QueryRow(t.Context(), `SELECT reason FROM agent_github_token_audit WHERE task_id=$1 AND outcome='failed'`, fx.TaskID).Scan(&reason)
	if !strings.HasPrefix(reason, "app_not_installed: ") {
		t.Fatalf("expected failed audit row with app_not_installed reason, got %q", reason)
	}
}
