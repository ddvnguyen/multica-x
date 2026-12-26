package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// multica issue plan — runtime-agnostic shim over the task-scoped plan routes
// (server/internal/handler/askplan.go) for runtimes that cannot carry the
// native `plan` MCP tool. One action per invocation: create, write or submit.

var issuePlanCmd = &cobra.Command{
	Use:   "plan [create|write|submit] <issue-id>",
	Short: "Propose a plan on an issue from a running task",
	Long: `Propose a plan on an issue from a running task.

Actions:
  create   Start a plan (title + outline of section headings).
  write    Write or replace one section, fenced by the previous revision.
  submit   Submit the plan for human review (parks the task).

Read the plan payload from a UTF-8 JSON file inside the task workdir, or pass
the equivalent flags. The card is the same native plan card used by the
mcp__multica__plan tool.`,
	RunE: runIssuePlan,
}

var issuePlanCreateCmd = &cobra.Command{
	Use:   "create <issue-id>",
	Short: "Start a plan",
	Args:  cobra.ExactArgs(1),
	RunE:  runIssuePlanCreate,
}

var issuePlanWriteCmd = &cobra.Command{
	Use:   "write <issue-id>",
	Short: "Write or replace one plan section",
	Args:  cobra.ExactArgs(1),
	RunE:  runIssuePlanWrite,
}

var issuePlanSubmitCmd = &cobra.Command{
	Use:   "submit <issue-id>",
	Short: "Submit a plan for review",
	Args:  cobra.ExactArgs(1),
	RunE:  runIssuePlanSubmit,
}

type issuePlanPayload struct {
	Action       string   `json:"action"`
	Title        string   `json:"title"`
	Outline      []string `json:"outline"`
	PlanID       string   `json:"plan_id"`
	BaseRevision *int     `json:"base_revision"`
	SectionID    string   `json:"section_id"`
	Heading      string   `json:"heading"`
	Markdown     string   `json:"markdown"`
	Section      *struct {
		SectionID string `json:"section_id"`
		Heading   string `json:"heading"`
		Markdown  string `json:"markdown"`
	} `json:"section"`
	Revision *int   `json:"revision"`
	Note     string `json:"note"`
}

func init() {
	for _, c := range []*cobra.Command{issuePlanCreateCmd, issuePlanWriteCmd, issuePlanSubmitCmd} {
		c.Flags().String("file", "", "Read the plan JSON from this UTF-8 file inside the task workdir")
		c.Flags().String("output", "table", "Output format: table or json")
		c.Flags().String("parent", "", "Upstream CLI compatibility only")
		c.Flags().Bool("allow-external-file", false, "Allow --file to read outside the current working directory")
	}
	issuePlanCreateCmd.Flags().String("title", "", "Plan title")
	issuePlanCreateCmd.Flags().StringSlice("outline", nil, "Section headings (comma-separated)")
	issuePlanWriteCmd.Flags().String("plan-id", "", "Plan id")
	issuePlanWriteCmd.Flags().Int("base-revision", 0, "Base revision")
	issuePlanWriteCmd.Flags().String("section-id", "", "Section id to replace")
	issuePlanWriteCmd.Flags().String("heading", "", "Section heading")
	issuePlanWriteCmd.Flags().String("markdown", "", "Section body")
	issuePlanSubmitCmd.Flags().String("plan-id", "", "Plan id")
	issuePlanSubmitCmd.Flags().Int("revision", 0, "Revision to submit")
	issuePlanSubmitCmd.Flags().String("note", "", "Reviewer note")

	issuePlanCmd.AddCommand(issuePlanCreateCmd)
	issuePlanCmd.AddCommand(issuePlanWriteCmd)
	issuePlanCmd.AddCommand(issuePlanSubmitCmd)
	issueCmd.AddCommand(issuePlanCmd)
}

func runIssuePlan(cmd *cobra.Command, args []string) error {
	action := ""
	rest := args
	if len(args) > 0 && (args[0] == "create" || args[0] == "write" || args[0] == "submit") {
		action = args[0]
		rest = args[1:]
	}
	if action == "" {
		if v, _ := cmd.Flags().GetString("action"); v != "" {
			action = v
		}
	}
	switch action {
	case "create":
		return runIssuePlanCreate(cmd, rest)
	case "write":
		return runIssuePlanWrite(cmd, rest)
	case "submit":
		return runIssuePlanSubmit(cmd, rest)
	}
	return fmt.Errorf("plan requires an action: create, write or submit")
}

func planReadFile(cmd *cobra.Command) (string, error) {
	path, _ := cmd.Flags().GetString("file")
	if path == "" {
		return "", nil
	}
	if err := ensureFileFlagWithinWorkdir(cmd, "file", "plan.json", path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read --file: %w", err)
	}
	if len(data) > 1<<20 {
		return "", fmt.Errorf("--file is larger than 1 MiB")
	}
	return string(data), nil
}

func runIssuePlanCreate(cmd *cobra.Command, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("plan create requires <issue-id>")
	}
	issueID := args[0]
	taskID := strings.TrimSpace(os.Getenv("MULTICA_TASK_ID"))
	if taskID == "" {
		return fmt.Errorf("plan create requires a running task: MULTICA_TASK_ID is unset; use the native plan tool when available")
	}
	workspaceID, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}

	raw, err := planReadFile(cmd)
	if err != nil {
		return err
	}
	var payload issuePlanPayload
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("--file must contain plan JSON: %w", err)
		}
	}
	if t, _ := cmd.Flags().GetString("title"); t != "" {
		payload.Title = t
	}
	if ol, _ := cmd.Flags().GetStringSlice("outline"); len(ol) > 0 {
		payload.Outline = ol
	}

	if payload.Title == "" {
		return fmt.Errorf("plan create requires a title")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssueRef(ctx, client, issueID)
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}

	path := fmt.Sprintf("/api/workspaces/%s/tasks/%s/plans", workspaceID, taskID)
	body := map[string]any{"title": payload.Title, "outline": payload.Outline}
	var resp map[string]any
	if err := client.PostJSON(ctx, path, body, &resp); err != nil {
		return fmt.Errorf("create plan: %w", err)
	}
	out, _ := cmd.Flags().GetString("output")
	if out == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("Plan %v created on %s (revision %v). Write sections with `multica issue plan write`, then submit.\n", resp["id"], issueRef.Display, resp["revision"])
	return nil
}

func runIssuePlanWrite(cmd *cobra.Command, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("plan write requires <issue-id>")
	}
	issueID := args[0]
	taskID := strings.TrimSpace(os.Getenv("MULTICA_TASK_ID"))
	if taskID == "" {
		return fmt.Errorf("plan write requires a running task: MULTICA_TASK_ID is unset; use the native plan tool when available")
	}
	workspaceID, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}

	raw, err := planReadFile(cmd)
	if err != nil {
		return err
	}
	var payload issuePlanPayload
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("--file must contain plan JSON: %w", err)
		}
	}
	if v, _ := cmd.Flags().GetString("plan-id"); v != "" {
		payload.PlanID = v
	}
	if cmd.Flags().Changed("base-revision") {
		v, _ := cmd.Flags().GetInt("base-revision")
		payload.BaseRevision = &v
	}
	if v, _ := cmd.Flags().GetString("section-id"); v != "" {
		payload.SectionID = v
	}
	if v, _ := cmd.Flags().GetString("heading"); v != "" {
		payload.Heading = v
	}
	if v, _ := cmd.Flags().GetString("markdown"); v != "" {
		payload.Markdown = v
	}

	sectionID := payload.SectionID
	heading := payload.Heading
	markdown := payload.Markdown
	if payload.Section != nil {
		if sectionID == "" {
			sectionID = payload.Section.SectionID
		}
		if heading == "" {
			heading = payload.Section.Heading
		}
		if markdown == "" {
			markdown = payload.Section.Markdown
		}
	}

	if payload.PlanID == "" {
		return fmt.Errorf("plan write requires plan_id")
	}
	if payload.BaseRevision == nil {
		return fmt.Errorf("plan write requires base_revision")
	}
	if heading == "" && markdown == "" {
		return fmt.Errorf("plan write requires heading or markdown")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssueRef(ctx, client, issueID)
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}

	path := fmt.Sprintf("/api/workspaces/%s/plans/%s/sections", workspaceID, payload.PlanID)
	body := map[string]any{
		"base_revision": *payload.BaseRevision,
		"section": map[string]any{
			"section_id": sectionID,
			"heading":    heading,
			"markdown":   markdown,
		},
	}
	var resp map[string]any
	if err := client.PutJSON(ctx, path, body, &resp); err != nil {
		return fmt.Errorf("write plan section: %w", err)
	}
	out, _ := cmd.Flags().GetString("output")
	if out == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("Section written; plan %v is now at revision %v on %s.\n", resp["id"], resp["revision"], issueRef.Display)
	return nil
}

func runIssuePlanSubmit(cmd *cobra.Command, args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("plan submit requires <issue-id>")
	}
	issueID := args[0]
	taskID := strings.TrimSpace(os.Getenv("MULTICA_TASK_ID"))
	if taskID == "" {
		return fmt.Errorf("plan submit requires a running task: MULTICA_TASK_ID is unset; use the native plan tool when available")
	}
	workspaceID, err := requireWorkspaceID(cmd)
	if err != nil {
		return err
	}

	raw, err := planReadFile(cmd)
	if err != nil {
		return err
	}
	var payload issuePlanPayload
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			return fmt.Errorf("--file must contain plan JSON: %w", err)
		}
	}
	if v, _ := cmd.Flags().GetString("plan-id"); v != "" {
		payload.PlanID = v
	}
	if cmd.Flags().Changed("revision") {
		v, _ := cmd.Flags().GetInt("revision")
		payload.Revision = &v
	}
	if v, _ := cmd.Flags().GetString("note"); v != "" {
		payload.Note = v
	}

	if payload.PlanID == "" {
		return fmt.Errorf("plan submit requires plan_id")
	}
	if payload.Revision == nil {
		return fmt.Errorf("plan submit requires revision")
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	issueRef, err := resolveIssueRef(ctx, client, issueID)
	if err != nil {
		return fmt.Errorf("resolve issue: %w", err)
	}

	path := fmt.Sprintf("/api/workspaces/%s/plans/%s/submit", workspaceID, payload.PlanID)
	body := map[string]any{"revision": *payload.Revision, "note": payload.Note}
	var resp map[string]any
	if err := client.PostJSON(ctx, path, body, &resp); err != nil {
		return fmt.Errorf("submit plan: %w", err)
	}
	out, _ := cmd.Flags().GetString("output")
	if out == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Printf("Plan %v revision %v submitted on %s. Task parked awaiting verdict.\n", resp["id"], resp["revision"], issueRef.Display)
	return nil
}
