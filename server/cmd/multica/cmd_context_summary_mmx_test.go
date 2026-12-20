package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func newContextSummaryTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "context-summary"}
	cmd.Flags().Int("min-comments", 8, "")
	cmd.Flags().Int("min-chars", 12000, "")
	cmd.Flags().Int("active-hours", 72, "")
	cmd.Flags().Int("limit", 20, "")
	cmd.Flags().String("summary-file", "", "")
	cmd.Flags().String("watermark-id", "", "")
	cmd.Flags().String("watermark-at", "", "")
	cmd.Flags().Int("source-count", 0, "")
	cmd.Flags().String("model", "", "")
	cmd.Flags().String("output", "json", "")
	return cmd
}

func setContextSummaryCLITestEnv(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("MULTICA_SERVER_URL", serverURL)
	t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
	// This harness runs inside a daemon task, so newAPIClient requires a
	// task-scoped token shape even for a fake server.
	t.Setenv("MULTICA_TOKEN", "mat_test-token")
}

func TestContextSummaryCLICandidatesGetPut(t *testing.T) {
	const issueID = "11111111-1111-1111-1111-111111111111"
	const watermarkID = "22222222-2222-2222-2222-222222222222"
	const watermarkAt = "2026-12-20T10:00:00Z"

	var putBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		base := "/api/workspaces/ws-1/mmx/context-summaries"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"/candidates":
			q := r.URL.Query()
			for key, want := range map[string]string{
				"min_comments": "11", "min_chars": "13000", "active_hours": "48", "limit": "7",
			} {
				if q.Get(key) != want {
					t.Errorf("%s = %q, want %q", key, q.Get(key), want)
				}
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"issue_id": issueID, "new_comments": 12}})
		case r.Method == http.MethodGet && r.URL.Path == base+"/issue/"+issueID:
			_ = json.NewEncoder(w).Encode(map[string]any{"summary_md": "stored digest", "model": "qwen4"})
		case r.Method == http.MethodPut && r.URL.Path == base+"/issue/"+issueID:
			if err := json.NewDecoder(r.Body).Decode(&putBody); err != nil {
				t.Errorf("decode PUT: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	setContextSummaryCLITestEnv(t, srv.URL)

	candidatesCmd := newContextSummaryTestCmd()
	_ = candidatesCmd.Flags().Set("min-comments", "11")
	_ = candidatesCmd.Flags().Set("min-chars", "13000")
	_ = candidatesCmd.Flags().Set("active-hours", "48")
	_ = candidatesCmd.Flags().Set("limit", "7")
	out, err := captureStdout(t, func() error { return runContextSummaryCandidates(candidatesCmd, nil) })
	if err != nil {
		t.Fatalf("candidates: %v", err)
	}
	if !strings.Contains(out, issueID) {
		t.Fatalf("candidates output = %q", out)
	}

	getCmd := newContextSummaryTestCmd()
	out, err = captureStdout(t, func() error { return runContextSummaryGet(getCmd, []string{"issue", issueID}) })
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !strings.Contains(out, "stored digest") {
		t.Fatalf("get output = %q", out)
	}

	if err := os.MkdirAll("/mnt/workspace/tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	summaryDir, err := os.MkdirTemp("/mnt/workspace/tmp", "cs-cli-")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(summaryDir) })
	summaryFile := filepath.Join(summaryDir, "summary.md")
	if err := os.WriteFile(summaryFile, []byte("local model digest"), 0o600); err != nil {
		t.Fatal(err)
	}
	putCmd := newContextSummaryTestCmd()
	for flag, value := range map[string]string{
		"summary-file": summaryFile, "watermark-id": watermarkID,
		"watermark-at": watermarkAt, "source-count": "9", "model": "qwen4",
	} {
		if err := putCmd.Flags().Set(flag, value); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := captureStdout(t, func() error {
		return runContextSummaryPut(putCmd, []string{"issue", issueID})
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if putBody == nil {
		t.Fatal("PUT body never reached the fake server")
	}
	if putBody["summary_md"] != "local model digest" || putBody["model"] != "qwen4" || putBody["watermark_at"] != watermarkAt || putBody["source_count"] != float64(9) {
		t.Fatalf("PUT body = %#v", putBody)
	}
}
