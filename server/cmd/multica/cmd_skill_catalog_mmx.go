package main

import (
	"context"
	"fmt"
	"net/url"
	"os"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// M-1071: read-only catalog of workspace skills. Deliberately a sibling of
// `skill search` (which searches external installable skills), not a replacement:
// these commands reach skills already in this workspace, including deferred
// ones that are not hydrated into the runtime's native skill dirs.

var skillCatalogCmd = &cobra.Command{
	Use:   "catalog",
	Short: "Read-only catalog of workspace skills (preload/deferred auto-load)",
}

var skillCatalogListCmd = &cobra.Command{
	Use:   "list",
	Short: "List workspace skills (compact, no SKILL.md bodies)",
	RunE:  runSkillCatalogList,
}

var skillCatalogSearchCmd = &cobra.Command{
	Use:   "search <query>",
	Short: "Search workspace skills by name or description",
	Args:  cobra.ExactArgs(1),
	RunE:  runSkillCatalogSearch,
}

var skillCatalogLoadCmd = &cobra.Command{
	Use:   "load <name>",
	Short: "Load a workspace skill by name (use --file for a supporting file)",
	Args:  cobra.ExactArgs(1),
	RunE:  runSkillCatalogLoad,
}

func init() {
	skillCatalogCmd.AddCommand(skillCatalogListCmd)
	skillCatalogCmd.AddCommand(skillCatalogSearchCmd)
	skillCatalogCmd.AddCommand(skillCatalogLoadCmd)
	skillCmd.AddCommand(skillCatalogCmd)

	skillCatalogListCmd.Flags().String("output", "json", "Output format: table or json")
	skillCatalogListCmd.Flags().Int("limit", 8, "Maximum number of skills to return (1-50)")
	skillCatalogSearchCmd.Flags().String("output", "json", "Output format: table or json")
	skillCatalogSearchCmd.Flags().Int("limit", 8, "Maximum number of skills to return (1-50)")
	skillCatalogLoadCmd.Flags().String("file", "", "Supporting file path to load instead of SKILL.md")
	skillCatalogLoadCmd.Flags().String("output", "json", "Output format: text or json")
}

func skillCatalogClient(cmd *cobra.Command) (*cli.APIClient, string, context.Context, context.CancelFunc, error) {
	client, err := newSkillAPIClient(cmd)
	if err != nil {
		return nil, "", nil, nil, err
	}
	wsID, err := requireWorkspaceID(cmd)
	if err != nil {
		return nil, "", nil, nil, err
	}
	ctx, cancel := cli.APIContext(context.Background())
	return client, wsID, ctx, cancel, nil
}

func printSkillCatalogEntries(cmd *cobra.Command, entries []map[string]any) error {
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, entries)
	}
	if output != "table" {
		return fmt.Errorf("invalid output %q; valid values: table, json", output)
	}
	headers := []string{"ID", "NAME", "DESCRIPTION", "REVISION"}
	rows := make([][]string, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, []string{
			strVal(e, "id"), strVal(e, "name"), strVal(e, "description"), strVal(e, "revision"),
		})
	}
	cli.PrintTable(os.Stdout, headers, rows)
	return nil
}

func runSkillCatalogList(cmd *cobra.Command, _ []string) error {
	client, wsID, ctx, cancel, err := skillCatalogClient(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	limit, _ := cmd.Flags().GetInt("limit")
	query := url.Values{}
	query.Set("limit", fmt.Sprintf("%d", limit))
	var entries []map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+url.PathEscape(wsID)+"/mmx/skills/catalog?"+query.Encode(), &entries); err != nil {
		return fmt.Errorf("catalog list: %w", err)
	}
	return printSkillCatalogEntries(cmd, entries)
}

func runSkillCatalogSearch(cmd *cobra.Command, args []string) error {
	client, wsID, ctx, cancel, err := skillCatalogClient(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	query := url.Values{}
	query.Set("q", args[0])
	if limit, _ := cmd.Flags().GetInt("limit"); limit > 0 {
		query.Set("limit", fmt.Sprintf("%d", limit))
	}
	var entries []map[string]any
	if err := client.GetJSON(ctx, "/api/workspaces/"+url.PathEscape(wsID)+"/mmx/skills/catalog?"+query.Encode(), &entries); err != nil {
		return fmt.Errorf("catalog search: %w", err)
	}
	return printSkillCatalogEntries(cmd, entries)
}

func runSkillCatalogLoad(cmd *cobra.Command, args []string) error {
	client, wsID, ctx, cancel, err := skillCatalogClient(cmd)
	if err != nil {
		return err
	}
	defer cancel()
	path := "/api/workspaces/" + url.PathEscape(wsID) + "/mmx/skills/catalog/" + url.PathEscape(args[0])
	if file, _ := cmd.Flags().GetString("file"); file != "" {
		query := url.Values{}
		query.Set("file", file)
		path += "?" + query.Encode()
	}
	var skill map[string]any
	if err := client.GetJSON(ctx, path, &skill); err != nil {
		return fmt.Errorf("catalog load: %w", err)
	}
	output, _ := cmd.Flags().GetString("output")
	if output == "json" {
		return cli.PrintJSON(os.Stdout, skill)
	}
	if output != "text" {
		return fmt.Errorf("invalid output %q; valid values: text, json", output)
	}
	if file, _ := cmd.Flags().GetString("file"); file != "" {
		if nested, ok := skill["file"].(map[string]any); ok {
			fmt.Fprint(os.Stdout, strVal(nested, "content"))
			return nil
		}
		return fmt.Errorf("catalog load: no supporting file in response")
	}
	fmt.Fprint(os.Stdout, strVal(skill, "content"))
	return nil
}
