package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// mmxThreadResponse mirrors the server's mmxThreadResponse (handler/threads_mmx.go).
// Explicit fields only, so a future server field cannot leak into --output json.
type mmxThreadResponse struct {
	ID              string   `json:"id"`
	WorkspaceID     string   `json:"workspace_id"`
	ProjectID       string   `json:"project_id,omitempty"`
	IssueID         string   `json:"issue_id"`
	AllowedAgentIDs []string `json:"allowed_agent_ids"`
	CanManage       bool     `json:"can_manage"`
}

var workspaceThreadCmd = &cobra.Command{
	Use:   "thread [workspace-id|slug|prefix]",
	Short: "Resolve the Workspace or Project Thread's backing issue id",
	Long: "Resolves the MMX Thread for the workspace (no --project) or for a project " +
		"(with --project) and prints its backing issue id, so an agent run can post " +
		"reports and team talk into the thread with 'multica issue comment add'.",
	Args: cobra.MaximumNArgs(1),
	RunE: runWorkspaceThread,
}

func init() {
	workspaceThreadCmd.Flags().String("project", "", "Project reference (UUID, prefix, or name); empty resolves the Workspace Thread")
	workspaceThreadCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceCmd.AddCommand(workspaceThreadCmd)
}

func runWorkspaceThread(cmd *cobra.Command, args []string) error {
	workspaceID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}
	if workspaceID == "" {
		return fmt.Errorf("workspace ID is required: pass an id/slug/prefix as argument or set MULTICA_WORKSPACE_ID")
	}

	projectInput, _ := cmd.Flags().GetString("project")
	projectChanged := cmd.Flags().Changed("project")
	if projectChanged && strings.TrimSpace(projectInput) == "" {
		return fmt.Errorf("--project cannot be empty")
	}

	output, _ := cmd.Flags().GetString("output")
	if output != "table" && output != "json" {
		return fmt.Errorf("invalid output %q; valid values: table, json", output)
	}

	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	// resolveProjectID reads fetchProjectCandidates, which keys off client.WorkspaceID.
	client.WorkspaceID = workspaceID

	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()

	path := "/api/workspaces/" + url.PathEscape(workspaceID) + "/mmx/threads/resolve"
	if projectChanged && strings.TrimSpace(projectInput) != "" {
		projectRef, err := resolveProjectID(ctx, client, strings.TrimSpace(projectInput))
		if err != nil {
			return err
		}
		q := url.Values{}
		q.Set("project_id", projectRef.ID)
		path += "?" + q.Encode()
	}

	var resp mmxThreadResponse
	if err := client.GetJSON(ctx, path, &resp); err != nil {
		return fmt.Errorf("resolve thread: %w", err)
	}

	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "ISSUE_ID\t%s\n", resp.IssueID)
	fmt.Fprintf(tw, "ID\t%s\n", resp.ID)
	fmt.Fprintf(tw, "WORKSPACE_ID\t%s\n", resp.WorkspaceID)
	if resp.ProjectID != "" {
		fmt.Fprintf(tw, "PROJECT_ID\t%s\n", resp.ProjectID)
	}
	fmt.Fprintf(tw, "ALLOWED_AGENT_IDS\t%s\n", strings.Join(resp.AllowedAgentIDs, ","))
	fmt.Fprintf(tw, "CAN_MANAGE\t%t\n", resp.CanManage)
	return tw.Flush()
}
