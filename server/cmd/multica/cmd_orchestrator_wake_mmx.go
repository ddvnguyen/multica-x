package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/multica-ai/multica/server/internal/cli"
	"github.com/spf13/cobra"
)

func init() {
	wakeCmd := &cobra.Command{
		Use:     "wake",
		Short:   "Send or manage coalesced Orchestrator wake requests (M-1208)",
		GroupID: groupCore,
	}

	var (
		issue       string
		kind        string
		condition   string
		targetAgent string
		timeoutMin  int
		urgency     string
		note        string
	)
	orchCmd := &cobra.Command{
		Use:   "orchestrator",
		Short: "Send a coalesced wake request to the workspace Orchestrator",
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			wsID, err := requireWorkspaceID(cmd)
			if err != nil {
				return err
			}
			body := map[string]any{
				"issue":     issue,
				"kind":      kind,
				"condition": condition,
				"urgency":   urgency,
				"note":      note,
			}
			if targetAgent != "" {
				body["target_agent"] = targetAgent
			}
			if timeoutMin > 0 {
				body["timeout_min"] = timeoutMin
			}
			var out map[string]any
			if err := client.PostJSON(cmd.Context(), fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake", wsID), body, &out); err != nil {
				return err
			}
			return cli.PrintJSON(os.Stdout, out)
		},
	}
	orchCmd.Flags().StringVar(&issue, "issue", "", "Issue UUID or identifier (required)")
	orchCmd.Flags().StringVar(&kind, "kind", "check_condition", "check_condition | handoff | blocked | urgent")
	orchCmd.Flags().StringVar(&condition, "condition", "", "Dedupe condition key (required)")
	orchCmd.Flags().StringVar(&targetAgent, "target-agent", "", "Optional target agent UUID")
	orchCmd.Flags().IntVar(&timeoutMin, "timeout-min", 60, "Timeout in minutes")
	orchCmd.Flags().StringVar(&urgency, "urgency", "next_tick", "next_tick | now")
	orchCmd.Flags().StringVar(&note, "note", "", "Optional context note")
	_ = orchCmd.MarkFlagRequired("issue")
	_ = orchCmd.MarkFlagRequired("condition")

	var (
		batchStatus  string
		batchIDs     []string
		deferMinutes int
		batchNote    string
	)
	batchCmd := &cobra.Command{
		Use:       "batch <list|ack|defer|escalate>",
		Short:     "Manage Orchestrator wake batch items (Orchestrator/Owner only)",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"list", "ack", "defer", "escalate"},
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			wsID, err := requireWorkspaceID(cmd)
			if err != nil {
				return err
			}
			action := strings.ToLower(strings.TrimSpace(args[0]))
			var out map[string]any
			if action == "list" {
				path := fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake/batch", wsID)
				if batchStatus != "" {
					path += "?status=" + batchStatus
				}
				if err := client.GetJSON(cmd.Context(), path, &out); err != nil {
					return err
				}
				return cli.PrintJSON(os.Stdout, out)
			}
			body := map[string]any{
				"item_ids":      batchIDs,
				"defer_minutes": deferMinutes,
				"note":          batchNote,
			}
			if err := client.PostJSON(cmd.Context(), fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake/batch/%s", wsID, action), body, &out); err != nil {
				return err
			}
			return cli.PrintJSON(os.Stdout, out)
		},
	}
	batchCmd.Flags().StringVar(&batchStatus, "status", "", "Comma-separated status filter (list)")
	batchCmd.Flags().StringSliceVar(&batchIDs, "id", nil, "Wake batch item UUID (repeatable)")
	batchCmd.Flags().IntVar(&deferMinutes, "defer-minutes", 60, "Defer duration in minutes")
	batchCmd.Flags().StringVar(&batchNote, "note", "", "Optional reason/note")

	wakeCmd.AddCommand(orchCmd, batchCmd)
	rootCmd.AddCommand(wakeCmd)
}
