package main

import (
	"context"
	"fmt"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var contextSummaryCmd = &cobra.Command{
	Use:   "context-summary",
	Short: "Manage MMX context summaries",
}

var contextSummaryCandidatesCmd = &cobra.Command{
	Use:   "candidates",
	Short: "List stale context summary candidates",
	RunE:  runContextSummaryCandidates,
}

var contextSummaryGetCmd = &cobra.Command{
	Use:   "get <scope-type> <scope-id>",
	Short: "Get a context summary",
	Args:  exactArgs(2),
	RunE:  runContextSummaryGet,
}

var contextSummaryPutCmd = &cobra.Command{
	Use:   "put <scope-type> <scope-id>",
	Short: "Upsert a context summary",
	Args:  exactArgs(2),
	RunE:  runContextSummaryPut,
}

func init() {
	contextSummaryCandidatesCmd.Flags().Int("min-comments", 8, "Min comments")
	contextSummaryCandidatesCmd.Flags().Int("min-chars", 12000, "Min chars")
	contextSummaryCandidatesCmd.Flags().Int("active-hours", 72, "Active hours")
	contextSummaryCandidatesCmd.Flags().Int("limit", 20, "Limit")
	contextSummaryCandidatesCmd.Flags().String("output", "table", "Output format")
	contextSummaryGetCmd.Flags().String("output", "table", "Output format")
	contextSummaryPutCmd.Flags().String("summary-file", "", "Summary file")
	contextSummaryPutCmd.Flags().String("watermark-id", "", "Watermark item id")
	contextSummaryPutCmd.Flags().String("watermark-at", "", "Watermark at RFC3339")
	contextSummaryPutCmd.Flags().Int("source-count", 0, "Source count")
	contextSummaryPutCmd.Flags().String("model", "", "Model")
	contextSummaryPutCmd.Flags().String("output", "table", "Output format")

	contextSummaryCmd.AddCommand(contextSummaryCandidatesCmd)
	contextSummaryCmd.AddCommand(contextSummaryGetCmd)
	contextSummaryCmd.AddCommand(contextSummaryPutCmd)
	rootCmd.AddCommand(contextSummaryCmd)
}

func runContextSummaryCandidates(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	minComments, _ := cmd.Flags().GetInt("min-comments")
	minChars, _ := cmd.Flags().GetInt("min-chars")
	activeHours, _ := cmd.Flags().GetInt("active-hours")
	limit, _ := cmd.Flags().GetInt("limit")
	path := fmt.Sprintf("/api/workspaces/%s/mmx/context-summaries/candidates?min_comments=%d&min_chars=%d&active_hours=%d&limit=%d",
		client.WorkspaceID, minComments, minChars, activeHours, limit)
	var out []map[string]any
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ISSUE_ID\tNEW_COMMENTS\tNEW_CHARS\tTOTAL_COMMENTS")
	for _, c := range out {
		fmt.Fprintf(w, "%v\t%v\t%v\t%v\n", c["issue_id"], c["new_comments"], c["new_chars"], c["total_comments"])
	}
	return w.Flush()
}

func runContextSummaryGet(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	path := fmt.Sprintf("/api/workspaces/%s/mmx/context-summaries/%s/%s", client.WorkspaceID, args[0], args[1])
	var out map[string]any
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	fmt.Printf("%v\n", out["summary_md"])
	return nil
}

func runContextSummaryPut(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	summaryFile, _ := cmd.Flags().GetString("summary-file")
	data, err := os.ReadFile(summaryFile)
	if err != nil {
		return err
	}
	watermarkID, _ := cmd.Flags().GetString("watermark-id")
	watermarkAt, _ := cmd.Flags().GetString("watermark-at")
	sourceCount, _ := cmd.Flags().GetInt("source-count")
	model, _ := cmd.Flags().GetString("model")
	body := map[string]any{
		"summary_md":        string(data),
		"watermark_item_id": watermarkID,
		"watermark_at":      watermarkAt,
		"source_count":      sourceCount,
		"model":             model,
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	path := fmt.Sprintf("/api/workspaces/%s/mmx/context-summaries/%s/%s", client.WorkspaceID, args[0], args[1])
	var out map[string]any
	if err := client.PutJSON(ctx, path, body, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	fmt.Println("ok")
	return nil
}
