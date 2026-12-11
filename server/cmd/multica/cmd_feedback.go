package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/askplanmcp"
	"github.com/multica-ai/multica/server/internal/cli"
)

var feedbackCmd = &cobra.Command{
	Use:   "feedback",
	Short: "File an issue report (type/severity/text, host agent)",
	Long: `File an issue report about MMX, a workflow, the MCP layer, or anything else wrong.

The same endpoint the in-app Report-an-issue button uses (POST /api/feedback).
The report is stored with host "agent" and, when a Feedback project is
configured on the server, opens a triage card for the team — quote the
returned report id when you mention it.`,
	Example: `  multica feedback --type mcp --severity high --text "moct-mcp drops notes over 1 MiB"
  multica feedback --type workflow --text-file report.md --related-issue M-791
  echo "portal iframe renders blank" | multica feedback --type mmx --text-stdin`,
	Args: cobra.NoArgs,
	RunE: runFeedback,
}

func init() {
	feedbackCmd.Flags().String("type", "", "What the report is about: mmx, workflow, mcp, other (default other)")
	feedbackCmd.Flags().String("severity", "", "How bad it is: low, medium, high, critical (omit when unsure)")
	feedbackCmd.Flags().String("text", "", "Report text, first line becomes the triage card title")
	feedbackCmd.Flags().Bool("text-stdin", false, "Read the report text from stdin")
	feedbackCmd.Flags().String("text-file", "", "Read the report text from a file inside the workdir")
	feedbackCmd.Flags().String("related-issue", "", "Related issue id or identifier (e.g. M-791), carried into the report text")
	feedbackCmd.Flags().String("version", "", "Build tag stamped into host context (defaults to this CLI build)")
	feedbackCmd.Flags().String("output", "json", "Output format: table or json")
	feedbackCmd.GroupID = groupCore
}

func runFeedback(cmd *cobra.Command, _ []string) error {
	text, hasText, err := resolveTextFlag(cmd, "text")
	if err != nil {
		return err
	}
	if !hasText {
		return fmt.Errorf("--text, --text-stdin, or --text-file is required")
	}
	reportType, _ := cmd.Flags().GetString("type")
	severity, _ := cmd.Flags().GetString("severity")
	related, _ := cmd.Flags().GetString("related-issue")
	versionFlag, _ := cmd.Flags().GetString("version")
	stamp := strings.TrimSpace(versionFlag)
	if stamp == "" {
		stamp = strings.TrimSpace(version)
	}
	args := askplanmcp.ReportArgs{
		Text:         text,
		Type:         reportType,
		Severity:     severity,
		RelatedIssue: related,
		Version:      stamp,
	}
	if err := askplanmcp.ValidateReportArgs(args); err != nil {
		return err
	}
	body, err := askplanmcp.ReportFeedbackBody(args)
	if err != nil {
		return err
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	var result map[string]any
	if err := client.PostJSON(ctx, "/api/feedback", body, &result); err != nil {
		return fmt.Errorf("submit feedback: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "table" {
		cli.PrintTable(os.Stdout,
			[]string{"ID", "CREATED AT"},
			[][]string{{strVal(result, "id"), strVal(result, "created_at")}})
		return nil
	}
	return cli.PrintJSON(os.Stdout, result)
}

var feedbackListCmd = &cobra.Command{
	Use:   "list",
	Short: "List feedback reports in the current workspace",
	Args:  cobra.NoArgs,
	RunE:  runFeedbackList,
}

var feedbackTriageCmd = &cobra.Command{
	Use:   "triage <feedback-id>",
	Short: "Triage a feedback report: file a card, link an issue, or dismiss",
	Args:  cobra.ExactArgs(1),
	RunE:  runFeedbackTriage,
}

func init() {
	feedbackListCmd.Flags().String("status", "", "Filter by status: new, triaged, dismissed")
	feedbackListCmd.Flags().String("type", "", "Filter by type: mmx, workflow, mcp, other")
	feedbackListCmd.Flags().Bool("unlinked", false, "Only reports without a linked issue")
	feedbackListCmd.Flags().Int("limit", 50, "Max number of reports to return")
	feedbackListCmd.Flags().String("cursor", "", "Pagination cursor from a previous response")
	feedbackListCmd.Flags().String("output", "table", "Output format: table or json")
	feedbackCmd.AddCommand(feedbackListCmd)

	feedbackTriageCmd.Flags().Bool("file-card", false, "Backfill a triage card for this report")
	feedbackTriageCmd.Flags().String("link", "", "Link this report to an existing issue id/identifier")
	feedbackTriageCmd.Flags().Bool("dismiss", false, "Dismiss this report")
	feedbackTriageCmd.Flags().String("output", "json", "Output format: table or json")
	feedbackCmd.AddCommand(feedbackTriageCmd)
}

func runFeedbackList(cmd *cobra.Command, _ []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		if _, err := requireWorkspaceID(cmd); err != nil {
			return err
		}
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	status, _ := cmd.Flags().GetString("status")
	reportType, _ := cmd.Flags().GetString("type")
	unlinked, _ := cmd.Flags().GetBool("unlinked")
	limit, _ := cmd.Flags().GetInt("limit")
	cursor, _ := cmd.Flags().GetString("cursor")

	params := url.Values{}
	params.Set("workspace_id", client.WorkspaceID)
	if status != "" {
		params.Set("status", status)
	}
	if reportType != "" {
		params.Set("type", reportType)
	}
	if unlinked {
		params.Set("linked", "false")
	}
	if limit > 0 {
		params.Set("limit", fmt.Sprintf("%d", limit))
	}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	path := "/api/feedback?" + params.Encode()

	var resp map[string]any
	if err := client.GetJSON(ctx, path, &resp); err != nil {
		return fmt.Errorf("list feedback: %w", err)
	}
	items, _ := resp["items"].([]any)

	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, items)
	}

	headers := []string{"ID", "STATUS", "TYPE", "SEVERITY", "ISSUE", "MESSAGE"}
	rows := make([][]string, 0, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		msg := strVal(m, "message")
		if len(msg) > 60 {
			msg = msg[:60] + "…"
		}
		rows = append(rows, []string{
			strVal(m, "id"),
			strVal(m, "status"),
			strVal(m, "type"),
			strVal(m, "severity"),
			strVal(m, "issue_identifier"),
			msg,
		})
	}
	cli.PrintTable(os.Stdout, headers, rows)
	return nil
}

func runFeedbackTriage(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	feedbackID := args[0]
	fileCard, _ := cmd.Flags().GetBool("file-card")
	link, _ := cmd.Flags().GetString("link")
	dismiss, _ := cmd.Flags().GetBool("dismiss")

	count := 0
	if fileCard { count++ }
	if link != "" { count++ }
	if dismiss { count++ }
	if count != 1 {
		return fmt.Errorf("exactly one of --file-card, --link, --dismiss is required")
	}

	var action string
	body := map[string]any{}
	switch {
	case fileCard:
		action = "file_card"
	case link != "":
		action = "link_issue"
		issueID := link
		// Resolve an identifier (e.g. M-123) to a UUID via the issue API.
		if _, err := uuid.Parse(issueID); err != nil {
			var iss map[string]any
			if err := client.GetJSON(ctx, "/api/issues/"+issueID, &iss); err == nil {
				if id, ok := iss["id"].(string); ok && id != "" {
					issueID = id
				}
			}
		}
		body["issue_id"] = issueID
	case dismiss:
		action = "dismiss"
	}
	body["action"] = action

	var result map[string]any
	if err := client.PatchJSON(ctx, "/api/feedback/"+feedbackID, body, &result); err != nil {
		return fmt.Errorf("triage feedback: %w", err)
	}

	output, _ := cmd.Flags().GetString("output")
	if output == "table" {
		cli.PrintTable(os.Stdout,
			[]string{"ID", "STATUS", "ISSUE"},
			[][]string{{strVal(result, "id"), strVal(result, "status"), strVal(result, "issue_id")}})
		return nil
	}
	return cli.PrintJSON(os.Stdout, result)
}
