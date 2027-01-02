package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const workspaceThreadProjectID = "22222222-2222-2222-2222-222222222222"
const workspaceThreadWorkspaceIssueID = "33333333-3333-3333-3333-333333333333"
const workspaceThreadProjectIssueID = "44444444-4444-4444-4444-444444444444"

func newWorkspaceThreadTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "thread"}
	cmd.Flags().String("project", "", "")
	cmd.Flags().String("output", "table", "")
	return cmd
}

func setWorkspaceThreadTestEnv(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("MULTICA_SERVER_URL", serverURL)
	t.Setenv("MULTICA_WORKSPACE_ID", "workspace-1")
	t.Setenv("MULTICA_TOKEN", "mat_test-token")
}

func TestWorkspaceThreadResolvesWorkspaceThreadTable(t *testing.T) {
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		if r.URL.Path == "/api/workspaces/workspace-1/mmx/threads/resolve" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                "thread-ws",
				"workspace_id":      "workspace-1",
				"issue_id":          workspaceThreadWorkspaceIssueID,
				"allowed_agent_ids": []string{},
				"can_manage":        false,
			})
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setWorkspaceThreadTestEnv(t, srv.URL)

	cmd := newWorkspaceThreadTestCmd()
	_ = cmd.Flags().Set("output", "table")
	out, err := captureStdout(t, func() error { return runWorkspaceThread(cmd, nil) })
	if err != nil {
		t.Fatalf("runWorkspaceThread: %v", err)
	}
	if gotPath != "/api/workspaces/workspace-1/mmx/threads/resolve" {
		t.Fatalf("GET path = %q", gotPath)
	}
	if gotQuery != "" {
		t.Fatalf("query = %q, want none", gotQuery)
	}
	if !strings.Contains(out, workspaceThreadWorkspaceIssueID) {
		t.Fatalf("table output %q missing issue_id", out)
	}
	// ISSUE_ID must be the first line.
	lines := strings.Split(strings.TrimSpace(out), "\n")
	fields := strings.Fields(lines[0])
	if len(fields) == 0 || fields[0] != "ISSUE_ID" {
		t.Fatalf("first line = %q, want ISSUE_ID first", lines[0])
	}
}

func TestWorkspaceThreadResolvesProjectThreadJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/projects":
			q := r.URL.Query()
			if q.Get("workspace_id") != "workspace-1" {
				t.Errorf("workspace_id = %q", q.Get("workspace_id"))
			}
			if q.Get("include_archived") != "true" {
				t.Errorf("include_archived = %q", q.Get("include_archived"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"projects": []map[string]any{
					{"id": workspaceThreadProjectID, "title": "WorkflowManagement", "status": "active"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/workspaces/workspace-1/mmx/threads/resolve":
			if r.URL.Query().Get("project_id") != workspaceThreadProjectID {
				t.Errorf("project_id = %q", r.URL.Query().Get("project_id"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                "thread-proj",
				"workspace_id":      "workspace-1",
				"project_id":        workspaceThreadProjectID,
				"issue_id":          workspaceThreadProjectIssueID,
				"allowed_agent_ids": []string{},
				"can_manage":        false,
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	setWorkspaceThreadTestEnv(t, srv.URL)

	cmd := newWorkspaceThreadTestCmd()
	_ = cmd.Flags().Set("project", "2222") // UUID prefix (>=4 hex) exercises candidate fetch
	_ = cmd.Flags().Set("output", "json")
	out, err := captureStdout(t, func() error { return runWorkspaceThread(cmd, nil) })
	if err != nil {
		t.Fatalf("runWorkspaceThread: %v", err)
	}
	var resp mmxThreadResponse
	if err := json.Unmarshal([]byte(out), &resp); err != nil {
		t.Fatalf("decode CLI JSON %q: %v", out, err)
	}
	if resp.IssueID != workspaceThreadProjectIssueID {
		t.Fatalf("issue_id = %q, want %q", resp.IssueID, workspaceThreadProjectIssueID)
	}
	if resp.ProjectID != workspaceThreadProjectID {
		t.Fatalf("project_id = %q", resp.ProjectID)
	}
}

func TestWorkspaceThreadRejectsEmptyProject(t *testing.T) {
	requested := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setWorkspaceThreadTestEnv(t, srv.URL)

	cmd := newWorkspaceThreadTestCmd()
	if err := cmd.Flags().Set("project", ""); err != nil {
		t.Fatal(err)
	}
	cmd.Flags().Lookup("project").Changed = true

	_, err := captureStdout(t, func() error { return runWorkspaceThread(cmd, nil) })
	if err == nil || !strings.Contains(err.Error(), "--project cannot be empty") {
		t.Fatalf("error = %v, want --project cannot be empty", err)
	}
	if requested {
		t.Fatal("empty --project still reached the server")
	}
}

func TestWorkspaceThreadRejectsInvalidOutput(t *testing.T) {
	requested := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested = true
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	setWorkspaceThreadTestEnv(t, srv.URL)

	cmd := newWorkspaceThreadTestCmd()
	_ = cmd.Flags().Set("output", "yaml")
	_, err := captureStdout(t, func() error { return runWorkspaceThread(cmd, nil) })
	if err == nil || !strings.Contains(err.Error(), "invalid output") {
		t.Fatalf("error = %v, want invalid output", err)
	}
	if requested {
		t.Fatal("invalid --output still reached the server")
	}
}
