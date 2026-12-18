package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

// M-940 S1: git credential helper for agent runs.
//
// The daemon installs a per-run GIT_CONFIG_GLOBAL whose credential helper for
// https://github.com invokes `multica agent github-credential`. Git sends the
// credential request on stdin; this command asks the server's mmx-agent
// credential broker for a short-lived installation token scoped to the run's
// project repositories and prints it as username/password. No token is stored
// on disk, and the helper only ever authenticates with the task-scoped
// MULTICA_TOKEN — never the daemon user's gh login or git credentials.
var agentGitHubCredentialCmd = &cobra.Command{
	Use:    "github-credential [get|store|erase]",
	Short:  "Internal git credential helper: print a short-lived mmx-agent GitHub token",
	Hidden: true,
	Args:   cobra.MaximumNArgs(1),
	RunE:   runAgentGitHubCredential,
}

func init() {
	agentCmd.AddCommand(agentGitHubCredentialCmd)
}

func runAgentGitHubCredential(cmd *cobra.Command, args []string) error {
	action := "get"
	if len(args) > 0 {
		action = args[0]
	}
	// store/erase are no-ops: the helper never persists credentials.
	if action != "get" {
		return nil
	}

	fields, err := readGitCredentialRequest(cmd.InOrStdin())
	if err != nil {
		return fmt.Errorf("read git credential request: %w", err)
	}
	// Only answer for GitHub over HTTPS. Other hosts fall through to git's
	// default behavior (there is no other helper configured in the per-run
	// gitconfig, so git fails closed rather than using the host's credentials).
	if fields["protocol"] != "https" || fields["host"] != "github.com" {
		return nil
	}

	taskToken := strings.TrimSpace(os.Getenv("MULTICA_TOKEN"))
	if taskToken == "" {
		return fmt.Errorf("MULTICA_TOKEN not set: agent GitHub credentials require the active task credential")
	}
	serverURL := strings.TrimSpace(os.Getenv("MULTICA_SERVER_URL"))
	if serverURL == "" {
		return fmt.Errorf("MULTICA_SERVER_URL not set: agent GitHub credentials require the Multica server URL")
	}

	body := map[string]any{}
	if repoURL := gitHubRepoURLFromCredentialPath(fields["path"]); repoURL != "" {
		body["repo_url"] = repoURL
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := cli.NewAPIClient(serverURL, "", taskToken)
	var resp struct {
		Login  string                    `json:"login"`
		Tokens []agentGitHubBrokerToken `json:"tokens"`
	}
	if err := client.PostJSON(ctx, "/api/agent/github/token", body, &resp); err != nil {
		return fmt.Errorf("agent GitHub credential broker: %w", err)
	}
	token := selectAgentGitHubToken(resp.Tokens, fields["path"])
	if token == "" {
		return fmt.Errorf("agent GitHub credential broker returned no token for this repository")
	}
	username := strings.TrimSpace(resp.Login)
	if username == "" {
		username = "x-access-token"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "username=%s\npassword=%s\n", username, token)
	return nil
}

// readGitCredentialRequest parses git's key=value credential request from r.
func readGitCredentialRequest(r io.Reader) (map[string]string, error) {
	fields := map[string]string{}
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			break
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		fields[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return fields, nil
}

// gitHubRepoURLFromCredentialPath turns git's credential path ("owner/repo.git")
// into the canonical repository URL the broker matches against project repos.
func gitHubRepoURLFromCredentialPath(path string) string {
	path = strings.Trim(strings.TrimSpace(path), "/")
	if path == "" {
		return ""
	}
	parts := strings.SplitN(path, "/", 3)
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" {
		return ""
	}
	return "https://github.com/" + parts[0] + "/" + repo
}

// agentGitHubBrokerToken mirrors one entry of POST /api/agent/github/token.
type agentGitHubBrokerToken struct {
	Owner string   `json:"owner"`
	Repos []string `json:"repos"`
	Token string   `json:"token"`
}

// selectAgentGitHubToken picks the minted token whose owner/repos cover the
// requested repository, falling back to the first token when the request did
// not name a repository.
func selectAgentGitHubToken(tokens []agentGitHubBrokerToken, path string) string {
	if len(tokens) == 0 {
		return ""
	}
	path = strings.Trim(strings.TrimSpace(path), "/")
	owner, rest, _ := strings.Cut(path, "/")
	repo := strings.TrimSuffix(rest, ".git")
	if owner != "" && repo != "" {
		for _, tok := range tokens {
			if !strings.EqualFold(tok.Owner, owner) {
				continue
			}
			for _, name := range tok.Repos {
				if strings.EqualFold(name, repo) {
					return tok.Token
				}
			}
		}
		return ""
	}
	return tokens[0].Token
}
