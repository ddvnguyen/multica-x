package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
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
	fileHost := resp.Host
	if strings.TrimSpace(fileHost) == "" {
		fileHost = host
	}
	headersPath, metaPath := accessGrantFilePaths(fileHost)
	path := headersPath
	content := fmt.Sprintf("CF-Access-Client-Id: %s\nCF-Access-Client-Secret: %s\n", resp.ClientID, resp.ClientSecret)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return err
	}
	// also store grant metadata
	meta := accessGrantMeta{Host: resp.Host, ClientID: resp.ClientID, ExpiresAt: resp.ExpiresAt, GrantID: resp.GrantID}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal access grant metadata: %w", err)
	}
	if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
		return err
	}

	// Sanitize host before printing to prevent control character injection.
	safeHost := sanitizeHostForCLIOutput(resp.Host)
	fmt.Fprintf(cmd.OutOrStdout(), "granted %s -> %s (expires %s)\n", safeHost, path, resp.ExpiresAt)
	return nil
}

type accessGrantMeta struct {
	Host      string `json:"host"`
	ClientID  string `json:"client_id"`
	ExpiresAt string `json:"expires_at"`
	GrantID   string `json:"grant_id"`
}

// accessGrantFilePaths returns the .headers/.json paths for a host under
// ./.multica/access.
func accessGrantFilePaths(host string) (headersPath, metaPath string) {
	safe := sanitizeAccessFilename(host)
	dir := filepath.Join(".", ".multica", "access")
	return filepath.Join(dir, safe+".headers"), filepath.Join(dir, safe+".json")
}

// resolveAccessRevokeBody maps a revoke argument to a request body. A UUID is
// a grant_id. Anything else is treated as a HOST: the client_id/grant_id are
// read from the local .multica/access/<host>.json written by grant. Sending
// the raw host as client_id would 404, so a missing/unreadable local record
// is an error before any request is made.
func resolveAccessRevokeBody(target string) (map[string]any, string, error) {
	target = strings.TrimSpace(target)
	if _, err := uuid.Parse(target); err == nil {
		return map[string]any{"grant_id": target}, "", nil
	}
	host := target
	_, metaPath := accessGrantFilePaths(host)
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, host, fmt.Errorf("no local access grant found for host %s (expected %s): grant it first with `multica access grant <host>`", sanitizeHostForCLIOutput(host), metaPath)
	}
	var meta accessGrantMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, host, fmt.Errorf("could not parse %s: %w", metaPath, err)
	}
	if meta.GrantID != "" {
		return map[string]any{"grant_id": meta.GrantID}, host, nil
	}
	if meta.ClientID != "" {
		return map[string]any{"client_id": meta.ClientID}, host, nil
	}
	return nil, host, fmt.Errorf("no local access grant found for host %s (expected %s): grant it first with `multica access grant <host>`", sanitizeHostForCLIOutput(host), metaPath)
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
	body, host, err := resolveAccessRevokeBody(target)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := cli.NewAPIClient(serverURL, "", taskToken)
	var resp map[string]any
	if err := client.PostJSON(ctx, "/api/agent/access/revoke", body, &resp); err != nil {
		return fmt.Errorf("agent web access revoke: %w", err)
	}
	if host != "" {
		headersPath, metaPath := accessGrantFilePaths(host)
		_ = os.Remove(headersPath)
		_ = os.Remove(metaPath)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "revoked %s\n", sanitizeHostForCLIOutput(target))
	return nil
}

func sanitizeAccessFilename(host string) string {
	host = strings.ToLower(host)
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
