package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

var accessCmd = &cobra.Command{
	Use:   "access",
	Short: "Temporary per-run access to allowlisted hosts",
}

var accessGrantCmd = &cobra.Command{
	Use:   "grant <host>",
	Short: "Grant temporary access to an allowlisted host for the current run",
	Args:  cobra.ExactArgs(1),
	RunE:  runAccessGrant,
}

var accessRevokeCmd = &cobra.Command{
	Use:   "revoke <host-or-grant-id>",
	Short: "Revoke a previously granted temporary access",
	Args:  cobra.ExactArgs(1),
	RunE:  runAccessRevoke,
}

func init() {
	accessCmd.AddCommand(accessGrantCmd)
	accessCmd.AddCommand(accessRevokeCmd)
}

func runAccessGrant(cmd *cobra.Command, args []string) error {
	host := strings.TrimSpace(args[0])
	taskToken := strings.TrimSpace(os.Getenv("MULTICA_TOKEN"))
	if taskToken == "" {
		return fmt.Errorf("MULTICA_TOKEN not set: web access requires the active task credential")
	}
	serverURL := strings.TrimSpace(os.Getenv("MULTICA_SERVER_URL"))
	if serverURL == "" {
		return fmt.Errorf("MULTICA_SERVER_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := cli.NewAPIClient(serverURL, "", taskToken)
	var resp struct {
		Host         string `json:"host"`
		ClientID     string `json:"client_id"`
		ClientSecret string `json:"client_secret"`
		ExpiresAt    string `json:"expires_at"`
		GrantID      string `json:"grant_id"`
	}
	body := map[string]any{"host": host}
	if err := client.PostJSON(ctx, "/api/agent/access/grant", body, &resp); err != nil {
		return fmt.Errorf("agent web access broker: %w", err)
	}
	if resp.ClientID == "" || resp.ClientSecret == "" {
		return fmt.Errorf("broker returned no credentials")
	}

	dir := filepath.Join(".", ".multica", "access")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	safe := sanitizeAccessFilename(host)
	path := filepath.Join(dir, safe+".headers")
	content := fmt.Sprintf("CF-Access-Client-Id: %s\nCF-Access-Client-Secret: %s\n", resp.ClientID, resp.ClientSecret)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err
	}
	// also store grant metadata
	meta := map[string]any{"host": resp.Host, "client_id": resp.ClientID, "expires_at": resp.ExpiresAt, "grant_id": resp.GrantID}
	raw, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, safe+".json"), raw, 0o600)

	// Sanitize host before printing to prevent control character injection.
	safeHost := sanitizeHostForCLIOutput(resp.Host)
	fmt.Fprintf(cmd.OutOrStdout(), "granted %s -> %s (expires %s)\n", safeHost, path, resp.ExpiresAt)
	return nil
}

func runAccessRevoke(cmd *cobra.Command, args []string) error {
	target := strings.TrimSpace(args[0])
	taskToken := strings.TrimSpace(os.Getenv("MULTICA_TOKEN"))
	if taskToken == "" {
		return fmt.Errorf("MULTICA_TOKEN not set")
	}
	serverURL := strings.TrimSpace(os.Getenv("MULTICA_SERVER_URL"))
	if serverURL == "" {
		return fmt.Errorf("MULTICA_SERVER_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := cli.NewAPIClient(serverURL, "", taskToken)
	body := map[string]any{}
	if _, err := uuid.Parse(target); err == nil {
		body["grant_id"] = target
	} else {
		body["client_id"] = target
	}
	var resp map[string]any
	if err := client.PostJSON(ctx, "/api/agent/access/revoke", body, &resp); err != nil {
		return fmt.Errorf("agent web access revoke: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "revoked %s\n", target)
	return nil
}

func sanitizeAccessFilename(host string) string {
	var b strings.Builder
	for _, r := range host {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "._")
	if out == "" {
		out = "host"
	}
	return out
}

// sanitizeHostForCLIOutput strips control characters and non-printable bytes
// before echoing a hostname to stdout.
func sanitizeHostForCLIOutput(host string) string {
	var b strings.Builder
	for _, r := range host {
		if r >= 0x20 && r <= 0x7e {
			b.WriteRune(r)
		}
	}
	return b.String()
}
