package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var metricsCmd = &cobra.Command{
	Use:   "metrics",
	Short: "MMX metrics",
}

var metricsRsiRollupCmd = &cobra.Command{
	Use:   "rsi-rollup",
	Short: "Show RSI rollup",
	RunE:  runMetricsRsiRollup,
}

var metricsRunScoresCmd = &cobra.Command{
	Use:   "run-scores",
	Short: "List run scores",
	RunE:  runMetricsRunScores,
}

var issueIntakeCmd = &cobra.Command{
	Use:   "intake <issue-id>",
	Short: "Set task intake for an issue",
	Args:  cobra.ExactArgs(1),
	RunE:  runIssueIntake,
}

func init() {
	metricsRsiRollupCmd.Flags().String("since", "", "Since RFC3339")
	metricsRsiRollupCmd.Flags().String("until", "", "Until RFC3339")
	metricsRsiRollupCmd.Flags().String("view", "summary", "View: summary or cells")
	metricsRsiRollupCmd.Flags().String("output", "table", "Output format")
	metricsRunScoresCmd.Flags().Int("limit", 50, "Limit")
	metricsRunScoresCmd.Flags().String("issue-id", "", "Issue ID filter")
	metricsRunScoresCmd.Flags().String("role", "", "Role filter")
	metricsRunScoresCmd.Flags().String("complexity", "", "Complexity filter")
	metricsRunScoresCmd.Flags().Bool("summary-only", true, "Summary only")
	metricsRunScoresCmd.Flags().String("output", "table", "Output format")
	issueIntakeCmd.Flags().Int("complexity", 0, "Complexity 1-5")
	issueIntakeCmd.Flags().Int("est-files", 0, "Estimated files")
	issueIntakeCmd.Flags().Int("ac-count", 0, "AC count")
	issueIntakeCmd.Flags().String("layer", "", "Scope layer")
	issueIntakeCmd.Flags().String("output", "table", "Output format")

	metricsCmd.GroupID = groupCore
	metricsCmd.AddCommand(metricsRsiRollupCmd)
	metricsCmd.AddCommand(metricsRunScoresCmd)
	rootCmd.AddCommand(metricsCmd)
	issueCmd.AddCommand(issueIntakeCmd)
}

func runMetricsRsiRollup(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	q := url.Values{}
	if v, _ := cmd.Flags().GetString("since"); v != "" {
		q.Set("since", v)
	}
	if v, _ := cmd.Flags().GetString("until"); v != "" {
		q.Set("until", v)
	}
	if v, _ := cmd.Flags().GetString("view"); v != "" {
		q.Set("view", v)
	}
	path := fmt.Sprintf("/api/workspaces/%s/metrics/rsi-rollup", client.WorkspaceID)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out map[string]any
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	fmt.Printf("total_runs=%v avg_raw=%v avg_adj=%v infra=%v agent=%v\n", out["total_runs"], out["avg_raw_score"], out["avg_model_adj"], out["infra_failures"], out["agent_runs"])
	return nil
}

func runMetricsRunScores(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	limit, _ := cmd.Flags().GetInt("limit")
	summaryOnly, _ := cmd.Flags().GetBool("summary-only")
	// M-1278: build the query with url.Values so filter values are escaped.
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	q.Set("summary_only", strconv.FormatBool(summaryOnly))
	if v, _ := cmd.Flags().GetString("issue-id"); v != "" {
		q.Set("issue_id", v)
	}
	if v, _ := cmd.Flags().GetString("role"); v != "" {
		q.Set("role", v)
	}
	if v, _ := cmd.Flags().GetString("complexity"); v != "" {
		q.Set("complexity", v)
	}
	path := fmt.Sprintf("/api/workspaces/%s/metrics/run-scores?%s", client.WorkspaceID, q.Encode())
	var out map[string]any
	if err := client.GetJSON(ctx, path, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(b))
	return nil
}

func runIssueIntake(cmd *cobra.Command, args []string) error {
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	if client.WorkspaceID == "" {
		return fmt.Errorf("workspace id required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), cli.AtLeastAPITimeout(60*time.Second))
	defer cancel()
	complexity, _ := cmd.Flags().GetInt("complexity")
	estFiles, _ := cmd.Flags().GetInt("est-files")
	acCount, _ := cmd.Flags().GetInt("ac-count")
	layer, _ := cmd.Flags().GetString("layer")
	body := map[string]any{
		"complexity":      complexity,
		"scope_est_files": estFiles,
		"scope_ac_count":  acCount,
		"scope_layer":     layer,
	}
	// M-1278: escape the path segment; the server accepts issue UUIDs and
	// human-readable identifiers (e.g. M-1278).
	path := fmt.Sprintf("/api/workspaces/%s/issues/%s/intake", client.WorkspaceID, url.PathEscape(args[0]))
	var out map[string]any
	if err := client.PutJSON(ctx, path, body, &out); err != nil {
		return err
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, out)
	}
	fmt.Printf("ok: %v\n", out)
	return nil
}
