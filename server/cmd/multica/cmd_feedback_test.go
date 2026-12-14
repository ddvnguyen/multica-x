package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func newFeedbackTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "feedback"}
	cmd.Flags().String("type", "", "")
	cmd.Flags().String("severity", "", "")
	cmd.Flags().String("text", "", "")
	cmd.Flags().Bool("text-stdin", false, "")
	cmd.Flags().String("text-file", "", "")
	cmd.Flags().String("related-issue", "", "")
	cmd.Flags().String("version", "", "")
	cmd.Flags().String("output", "json", "")
	return cmd
}

// TestRunFeedbackPostsReportWithAgentHost is the CLI half of M-787 S4: the
// flags map onto POST /api/feedback with host "agent", and the created id
// prints on stdout.
func TestRunFeedbackPostsReportWithAgentHost(t *testing.T) {
	t.Chdir(t.TempDir())
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/feedback" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "fb-9", "created_at": "2026-12-08T00:00:00Z"})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)

	cmd := newFeedbackTestCmd()
	_ = cmd.Flags().Set("type", "mcp")
	_ = cmd.Flags().Set("severity", "high")
	_ = cmd.Flags().Set("text", "moct-mcp drops notes over 1 MiB")
	_ = cmd.Flags().Set("related-issue", "M-791")

	out, err := captureStdout(t, func() error { return runFeedback(cmd, nil) })
	if err != nil {
		t.Fatalf("runFeedback: %v", err)
	}
	if body["message"] != "moct-mcp drops notes over 1 MiB\n\nrelated issue: M-791" {
		t.Errorf("message = %q", body["message"])
	}
	if body["type"] != "mcp" || body["severity"] != "high" {
		t.Errorf("type/severity = %v/%v, want mcp/high", body["type"], body["severity"])
	}
	host, _ := body["host"].(map[string]any)
	if host == nil || host["host"] != "agent" {
		t.Errorf("host = %v, want agent host", body["host"])
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode stdout JSON: %v\n%s", err, out)
	}
	if got["id"] != "fb-9" {
		t.Errorf("stdout = %#v, want created report", got)
	}
}

func TestRunFeedbackTableOutput(t *testing.T) {
	t.Chdir(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "fb-9", "created_at": "2026-12-08T00:00:00Z"})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)

	cmd := newFeedbackTestCmd()
	_ = cmd.Flags().Set("text", "Lane looks wrong")
	_ = cmd.Flags().Set("output", "table")

	out, err := captureStdout(t, func() error { return runFeedback(cmd, nil) })
	if err != nil {
		t.Fatalf("runFeedback: %v", err)
	}
	if !strings.Contains(out, "fb-9") {
		t.Errorf("table output should carry the report id: %q", out)
	}
}

func TestRunFeedbackRequiresText(t *testing.T) {
	t.Chdir(t.TempDir())
	cmd := newFeedbackTestCmd()
	_ = cmd.Flags().Set("type", "mmx")
	if err := runFeedback(cmd, nil); err == nil || !strings.Contains(err.Error(), "--text") {
		t.Fatalf("err = %v, want missing-text error", err)
	}
}

func TestRunFeedbackRejectsBadType(t *testing.T) {
	t.Chdir(t.TempDir())
	cmd := newFeedbackTestCmd()
	_ = cmd.Flags().Set("text", "Broken")
	_ = cmd.Flags().Set("type", "sms")
	if err := runFeedback(cmd, nil); err == nil || !strings.Contains(err.Error(), "type must be one of") {
		t.Fatalf("err = %v, want type error", err)
	}
}

func TestRunFeedbackRefusalMentionsSubmit(t *testing.T) {
	t.Chdir(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":"too many"}`)
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)

	cmd := newFeedbackTestCmd()
	_ = cmd.Flags().Set("text", "Spam?")
	if err := runFeedback(cmd, nil); err == nil || !strings.Contains(err.Error(), "submit feedback") {
		t.Fatalf("err = %v, want wrapped submit error", err)
	}
}
