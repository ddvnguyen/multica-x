package main

import (
	"context"
	"fmt"
	"os"
	"strings"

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


func init() {
}

