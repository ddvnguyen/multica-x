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

func newIssueQuestionAskTestCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "ask"}
	cmd.Flags().String("file", "", "")
	cmd.Flags().String("content-file", "", "")
	cmd.Flags().String("parent", "", "")
	cmd.Flags().String("output", "json", "")
	cmd.Flags().Bool("allow-external-file", false, "")
	cmd.Flags().String("workspace-id", "", "")
	cmd.Flags().String("profile", "", "")
	cmd.Flags().String("server-url", "", "")
	return cmd
}

func questionAskFixture() issueQuestionAskPayload {
	return issueQuestionAskPayload{
		Questions: []issueQuestionAskQuestion{{
			Title: "Which approach?",
			Type:  "multiple",
			Options: []issueQuestionAskOption{
				{Label: "Option A", Recommended: true},
				{Label: "Option B"},
			},
		}},
	}
}

func TestAskShimFromPayloadMapsUpstreamQuestionsToForkLimits(t *testing.T) {
	req, err := askShimFromPayload(questionAskFixture(), "why it matters")
	if err != nil {
		t.Fatalf("map: %v", err)
	}
	if req.TimeoutAction != "wait" || req.Context != "why it matters" {
		t.Fatalf("unexpected request header: %#v", req)
	}
	q := req.Questions[0]
	if q.Prompt != "Which approach?" || !q.Multiple || !q.Options[0].Default || q.Options[1].Default {
		t.Fatalf("unexpected mapping: %#v", q)
	}
}

func TestAskShimFromPayloadRejectsOutsideForkContract(t *testing.T) {
	tooLong := strings.Repeat("x", 301)
	tooLongLabel := strings.Repeat("y", 41)
	tooLongDescription := strings.Repeat("z", 201)
	noOther := false

	cases := []struct {
		name    string
		mutate  func(*issueQuestionAskPayload)
		context string
		want    string
	}{
		{"five options", func(p *issueQuestionAskPayload) {
			p.Questions[0].Options = append(p.Questions[0].Options,
				issueQuestionAskOption{Label: "C"}, issueQuestionAskOption{Label: "D"}, issueQuestionAskOption{Label: "E"})
		}, "", "allows 2 to 4"},
		{"allow_other false", func(p *issueQuestionAskPayload) { p.Questions[0].AllowOther = &noOther }, "", "allow_other=false"},
		{"question description", func(p *issueQuestionAskPayload) { p.Questions[0].Description = "detail" }, "", "description is not supported"},
		{"unknown type", func(p *issueQuestionAskPayload) { p.Questions[0].Type = "scale" }, "", "not supported"},
		{"long prompt", func(p *issueQuestionAskPayload) { p.Questions[0].Title = tooLong }, "", "300 bytes"},
		{"long label", func(p *issueQuestionAskPayload) { p.Questions[0].Options[0].Label = tooLongLabel }, "", "40 bytes"},
		{"long option description", func(p *issueQuestionAskPayload) { p.Questions[0].Options[0].Description = tooLongDescription }, "", "200"},
		{"long context", func(p *issueQuestionAskPayload) {}, strings.Repeat("c", 1201), "context is 1201 bytes"},
		{"no questions", func(p *issueQuestionAskPayload) { p.Questions = nil }, "", "1 to 6"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := questionAskFixture()
			tc.mutate(&p)
			_, err := askShimFromPayload(p, tc.context)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestRunIssueQuestionAskPostsToExistingTaskAskRoute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	const issueID = "11111111-1111-7111-8111-111111111111"
	payload := questionAskFixture()
	payload.Text = "why"
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "questions.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Fatalf("method = %s", r.Method)
		}
		if want := "/api/workspaces/ws-1/tasks/task-abc/ask"; r.URL.Path != want {
			t.Fatalf("path = %q, want %q", r.URL.Path, want)
		}
		if got := r.Header.Get("X-Task-ID"); got != "task-abc" {
			t.Fatalf("X-Task-ID = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"card_id": "card-1", "issue_id": issueID, "status": "awaiting_human",
		})
	}))
	defer srv.Close()
	setCLITestServerEnv(t, srv.URL)
	t.Setenv("MULTICA_AGENT_ID", "")
	t.Setenv("MULTICA_TASK_ID", "task-abc")
	t.Setenv("MULTICA_TOKEN", "mat_test")

	cmd := newIssueQuestionAskTestCmd()
	_ = cmd.Flags().Set("file", "questions.json")
	stderr := captureStderr(t)
	out, err := captureStdout(t, func() error { return runIssueQuestionAsk(cmd, []string{issueID}) })
	warning := stderr.read()
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if gotBody["timeout_action"] != "wait" || gotBody["context"] != "why" {
		t.Fatalf("body header = %#v", gotBody)
	}
	questions, _ := gotBody["questions"].([]any)
	if len(questions) != 1 {
		t.Fatalf("questions = %#v", gotBody)
	}
	q, _ := questions[0].(map[string]any)
	if q["multiple"] != true || q["prompt"] != "Which approach?" {
		t.Fatalf("question = %#v", q)
	}
	if !strings.Contains(out, `"next_action": "end_turn"`) {
		t.Fatalf("missing turn-end guidance: %s", out)
	}
	if !strings.Contains(warning, "not idempotent") {
		t.Fatalf("missing idempotency warning: %s", warning)
	}
}

func TestRunIssueQuestionAskGuardsWorkdirAndTaskContext(t *testing.T) {
	parent := t.TempDir()
	outside := filepath.Join(parent, "outside.json")
	if err := os.WriteFile(outside, []byte(`{"questions":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "workdir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	setCLITestServerEnv(t, "http://127.0.0.1:1")
	t.Setenv("MULTICA_AGENT_ID", "")
	t.Setenv("MULTICA_TASK_ID", "task-abc")
	t.Setenv("MULTICA_TOKEN", "mat_test")

	t.Run("outside workdir", func(t *testing.T) {
		cmd := newIssueQuestionAskTestCmd()
		_ = cmd.Flags().Set("file", "../outside.json")
		err := runIssueQuestionAsk(cmd, []string{"11111111-1111-7111-8111-111111111111"})
		if err == nil || !strings.Contains(err.Error(), "outside the current working directory") {
			t.Fatalf("error = %v, want workdir guard", err)
		}
	})

	t.Run("missing task id", func(t *testing.T) {
		t.Setenv("MULTICA_TASK_ID", "")
		cmd := newIssueQuestionAskTestCmd()
		err := runIssueQuestionAsk(cmd, []string{"11111111-1111-7111-8111-111111111111"})
		if err == nil || !strings.Contains(err.Error(), "MULTICA_TASK_ID") {
			t.Fatalf("error = %v, want task-id guard", err)
		}
	})
}
