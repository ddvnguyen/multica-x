package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// turnEndRouterSettingsResponse mirrors the server's TurnEndRouterSettingsResponse.
type turnEndRouterSettingsResponse struct {
	Mode                       string `json:"mode"`
	ModeSet                    bool   `json:"mode_set"`
	Editable                   bool   `json:"editable"`
}

var workspaceTurnEndRouterCmd = &cobra.Command{
	Use:   "turn-end-router",
	Short: "Get or set the workspace turn-end router mode",
}

var workspaceTurnEndRouterGetCmd = &cobra.Command{
	Use:   "get [workspace-id|slug|prefix]",
	Short: "Get the workspace turn-end router mode",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runWorkspaceTurnEndRouterGet,
}

var workspaceTurnEndRouterSetCmd = &cobra.Command{
	Use:   "set [workspace-id|slug|prefix]",
	Short: "Set the workspace turn-end router mode",
	Args:  cobra.MaximumNArgs(1),
	RunE:  runWorkspaceTurnEndRouterSet,
}

func init() {
	workspaceTurnEndRouterSetCmd.Flags().String("mode", "", "Mode: off, shadow, or on (required)")
	workspaceTurnEndRouterGetCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceTurnEndRouterSetCmd.Flags().String("output", "table", "Output format: table or json")
	workspaceTurnEndRouterCmd.AddCommand(workspaceTurnEndRouterGetCmd)
	workspaceTurnEndRouterCmd.AddCommand(workspaceTurnEndRouterSetCmd)
	workspaceCmd.AddCommand(workspaceTurnEndRouterCmd)
}

func runWorkspaceTurnEndRouterGet(cmd *cobra.Command, args []string) error {
	workspaceID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}
	if workspaceID == "" {
		return fmt.Errorf("workspace ID is required: pass an id/slug/prefix as argument or set MULTICA_WORKSPACE_ID")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	var resp turnEndRouterSettingsResponse
	path := "/api/workspaces/" + url.PathEscape(workspaceID) + "/turn-end-router"
	if err := client.GetJSON(ctx, path, &resp); err != nil {
		return fmt.Errorf("get turn-end router settings: %w", err)
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Fprintf(os.Stdout, "MODE\t%s\nMODE_SET\t%t\nEDITABLE\t%t\n", resp.Mode, resp.ModeSet, resp.Editable)
	return nil
}

func runWorkspaceTurnEndRouterSet(cmd *cobra.Command, args []string) error {
	mode, _ := cmd.Flags().GetString("mode")
	mode = strings.TrimSpace(mode)
	if mode != "off" && mode != "shadow" && mode != "on" {
		return fmt.Errorf("--mode must be off, shadow, or on")
	}
	workspaceID, err := resolveWorkspaceArg(cmd, args)
	if err != nil {
		return err
	}
	if workspaceID == "" {
		return fmt.Errorf("workspace ID is required: pass an id/slug/prefix as argument or set MULTICA_WORKSPACE_ID")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := cli.APIContext(context.Background())
	defer cancel()
	body := map[string]any{"mode": mode}
	var resp turnEndRouterSettingsResponse
	path := "/api/workspaces/" + url.PathEscape(workspaceID) + "/turn-end-router"
	if err := client.PutJSON(ctx, path, body, &resp); err != nil {
		return fmt.Errorf("set turn-end router settings: %w", err)
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, resp)
	}
	fmt.Fprintf(os.Stdout, "MODE\t%s\n", resp.Mode)
	return nil
}