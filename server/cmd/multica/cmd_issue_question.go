package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/askplanmcp"
	"github.com/multica-ai/multica/server/internal/cli"
)

// multica issue question ask — the runtime-agnostic way to post a structured
// question on an issue. Upstream Multica puts questions on a comment column and
// resumes the run from a member's reply; MMX already has the ask/plan card in
// its own `agent_question_card` table with escalation, timeout and provenance.
// This command is a thin shim: it validates an upstream-shaped JSON payload
// against the fork's limits, maps it onto the existing task-scoped /ask request,
// and never creates a second source of truth.

var issueQuestionCmd = &cobra.Command{
	Use:   "question",
	Short: "Ask a structured question on an issue",
	Long: `Ask a structured question on an issue from a running task.

The card is the same native ask/plan card used by the mcp__multica__ask tool: one
card, 1 to 6 questions with 2 to 4 options each, and always a written answer
field. The answer resumes this task.`,
}

var issueQuestionAskCmd = &cobra.Command{
	Use:   "ask <issue-id>",
	Short: "Post a question card and end the turn",
	Args:  exactArgs(1),
	Long: `Post a structured question card on an issue and end the run.

Read the questions from a UTF-8 JSON file inside the task workdir:

  {
    "text": "Why the question matters (optional)",
    "questions": [
      {
        "id": "choice",
        "title": "Which approach should we take?",
        "type": "single",
        "options": [
          {"id": "a", "label": "Option A", "description": "What it changes", "recommended": true},
          {"id": "b", "label": "Option B", "description": "What it changes"}
        ]
      }
    ]
  }

Limits are the fork's ask-card limits, not upstream v0.17's: 1 to 6 questions,
2 to 4 options per question, context up to 1200 bytes, prompt up to 300 bytes,
label up to 40 bytes and option description up to 200 bytes. Cards with 5 or 6
options, a question-level "description", or "allow_other": false are rejected
outright — merge the detail into the prompt/context, and note that the fork card
always offers a written answer. Use --content-file instead of "text" for long
context. --parent is accepted for upstream CLI compatibility, but the server
binds the card's trigger comment from the running task; it does not change the
thread.

The POST is not idempotent and does not carry an Idempotency-Key. After an
uncertain transport failure, check 'multica question list <issue-id>' before
retrying instead of blindly posting a second card. In a pooled session the
daemon's MULTICA_TASK_ENV_FILE overlay supplies the active task token and ids.

This command is for runtimes that cannot carry MCP ask/plan tools. When those
tools are available, prefer mcp__multica__ask. Answers are given with
'multica question list' / 'multica question answer' or in the MMX UI.`,
	RunE: runIssueQuestionAsk,
}

func init() {
	issueQuestionAskCmd.Flags().String("file", "", "Read the question JSON from this UTF-8 file inside the task workdir")
	issueQuestionAskCmd.Flags().String("content-file", "", "Read the card context from this UTF-8 file inside the task workdir")
	issueQuestionAskCmd.Flags().String("parent", "", "Upstream CLI compatibility only; the server binds the trigger comment from the running task")
	issueQuestionAskCmd.Flags().String("output", "table", "Output format: table or json")
	issueQuestionAskCmd.Flags().Bool("allow-external-file", false, "Allow --file / --content-file to read outside the current working directory")
	issueQuestionCmd.AddCommand(issueQuestionAskCmd)
	issueCmd.AddCommand(issueQuestionCmd)
}

// Upstream question-card JSON. Option/question ids are accepted and ignored:
// the fork card indexes options by position.
type issueQuestionAskPayload struct {
	Text      string                     `json:"text"`
	Questions []issueQuestionAskQuestion `json:"questions"`
}

type issueQuestionAskQuestion struct {
	ID          string                   `json:"id"`
	Type        string                   `json:"type"`
	Title       string                   `json:"title"`
	Description string                   `json:"description"`
	Options     []issueQuestionAskOption `json:"options"`
	AllowOther  *bool                    `json:"allow_other"`
}

type issueQuestionAskOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Recommended bool   `json:"recommended"`
}

// askShim* mirrors handler.askRequest; the handler stays authoritative and the
// execenv/askplanmcp parity test pins these limits to it.
type askShimOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Default     bool   `json:"default,omitempty"`
}

type askShimQuestion struct {
	Prompt   string          `json:"prompt"`
	Multiple bool            `json:"multiple"`
	Options  []askShimOption `json:"options"`
}

type askShimRequest struct {
	Context       string            `json:"context,omitempty"`
	TimeoutAction string            `json:"timeout_action"`
	Questions     []askShimQuestion `json:"questions"`
}

type askShimResponse struct {
	CardID  string `json:"card_id"`
	IssueID string `json:"issue_id"`
	Status  string `json:"status"`
}

func askShimFromPayload(p issueQuestionAskPayload, contextText string) (askShimRequest, error) {
	if contextText == "" {
		contextText = p.Text
	}
	if len(contextText) > askplanmcp.AskContextLimit {
		return askShimRequest{}, fmt.Errorf("context is %d bytes; the card allows at most %d (use --content-file)", len(contextText), askplanmcp.AskContextLimit)
	}
	if len(p.Questions) == 0 || len(p.Questions) > askplanmcp.AskMaxQuestions {
		return askShimRequest{}, fmt.Errorf("questions must contain 1 to %d entries", askplanmcp.AskMaxQuestions)
	}

	out := askShimRequest{
		Context:       contextText,
		TimeoutAction: "wait",
		Questions:     make([]askShimQuestion, 0, len(p.Questions)),
	}
	for i, q := range p.Questions {
		at := fmt.Sprintf("questions[%d]", i)
		if q.Description != "" {
			return askShimRequest{}, fmt.Errorf("%s.description is not supported by the fork card; fold it into title or --content-file within the byte limits", at)
		}
		multiple := false
		switch strings.ToLower(strings.TrimSpace(q.Type)) {
		case "", "single":
		case "multiple":
			multiple = true
		default:
			return askShimRequest{}, fmt.Errorf("%s.type %q is not supported; use \"single\" or \"multiple\"", at, q.Type)
		}
		if q.AllowOther != nil && !*q.AllowOther {
			return askShimRequest{}, fmt.Errorf("%s.allow_other=false is not supported: the fork card always offers a written answer", at)
		}
		if len(q.Title) == 0 || len(q.Title) > askplanmcp.AskPromptLimit {
			return askShimRequest{}, fmt.Errorf("%s.title must be 1 to %d bytes; this fork counts bytes, not characters", at, askplanmcp.AskPromptLimit)
		}
		if len(q.Options) < askplanmcp.AskMinOptions || len(q.Options) > askplanmcp.AskMaxOptions {
			return askShimRequest{}, fmt.Errorf("%s has %d options; the fork card allows %d to %d (upstream v0.17 allows 2 to 6) — split or merge them, never silently drop any", at, len(q.Options), askplanmcp.AskMinOptions, askplanmcp.AskMaxOptions)
		}
		options := make([]askShimOption, 0, len(q.Options))
		defaults := 0
		for j, o := range q.Options {
			oat := fmt.Sprintf("%s.options[%d]", at, j)
			if len(o.Label) == 0 || len(o.Label) > askplanmcp.AskLabelLimit {
				return askShimRequest{}, fmt.Errorf("%s.label must be 1 to %d bytes", oat, askplanmcp.AskLabelLimit)
			}
			if len(o.Description) > askplanmcp.AskDescriptionLimit {
				return askShimRequest{}, fmt.Errorf("%s.description is %d bytes; the limit is %d — fold the rest into --content-file", oat, len(o.Description), askplanmcp.AskDescriptionLimit)
			}
			if o.Recommended {
				defaults++
			}
			options = append(options, askShimOption{Label: o.Label, Description: o.Description, Default: o.Recommended})
		}
		if !multiple && defaults > 1 {
			return askShimRequest{}, fmt.Errorf("%s has %d recommended options; a single-choice card allows at most one", at, defaults)
		}
		out.Questions = append(out.Questions, askShimQuestion{Prompt: q.Title, Multiple: multiple, Options: options})
	}
	return out, nil
}

// readAskWorkdirFile applies the MUL-4252 workdir containment guard before
// reading an agent-supplied file, so a stale machine-shared file cannot be
// silently posted as a question.
func readAskWorkdirFile(cmd *cobra.Command, flag, label string) (string, error) {
	path, _ := cmd.Flags().GetString(flag)
	if path == "" {
		return "", nil
	}
	if err := ensureFileFlagWithinWorkdir(cmd, flag, label, path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read --%s: %w", flag, err)
	}
	if len(data) > 1<<20 {
		return "", fmt.Errorf("--%s is larger than 1 MiB; keep question cards small", flag)
	}
	return string(data), nil
}

func runIssueQuestionAsk(cmd *cobra.Command, args []string) error {
	taskID := strings.TrimSpace(os.Getenv("MULTICA_TASK_ID"))
	if taskID == "" {
		return fmt.Errorf("question ask requires a running task: MULTICA_TASK_ID is unset; use the native ask tool when available")
	}
	workspaceID, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}
	raw, err := readAskWorkdirFile(cmd, "file", "questions.json")
	if err != nil {
		return err
	}
	if raw == "" {
		return fmt.Errorf("--file is required: write the question JSON inside the task workdir")
	}
	contextFile, err := readAskWorkdirFile(cmd, "content-file", "context.md")
	if err != nil {
		return err
	}

	var payload issueQuestionAskPayload
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return fmt.Errorf("--file must contain the upstream question JSON: %w", err)
	}
	if strings.TrimSpace(payload.Text) != "" && strings.TrimSpace(contextFile) != "" {
		return fmt.Errorf("pass context either in the JSON \"text\" field or --content-file, not both")
	}
	if parent, _ := cmd.Flags().GetString("parent"); parent != "" {
		fmt.Fprintln(os.Stderr, "note: --parent is accepted for CLI compatibility; this fork binds the card's trigger comment from the running task.")
	}
	body, err := askShimFromPayload(payload, contextFile)
	if err != nil {
		return err
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssueRef(ctx, client, args[0])
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}

	path := fmt.Sprintf("/api/workspaces/%s/tasks/%s/ask", workspaceID, taskID)
	var resp askShimResponse
	if err := client.PostJSON(ctx, path, body, &resp); err != nil {
		return fmt.Errorf("post question card: %w", err)
	}
	fmt.Fprintln(os.Stderr, "Card posted. This POST is not idempotent: after an uncertain failure, check `multica question list <issue-id>` before retrying.")

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, map[string]any{
			"card_id":     resp.CardID,
			"issue_id":    resp.IssueID,
			"status":      resp.Status,
			"next_action": "end_turn",
		})
	}
	fmt.Printf("Question card %s posted on %s (%s). End your turn; the answer starts your next run.\n", resp.CardID, issueRef.Display, resp.Status)
	return nil
}
