package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestSelectAgentGitHubToken_CoversRepo(t *testing.T) {
	tokens := []agentGitHubBrokerToken{
		{Owner: "octo", Repos: []string{"repo"}, Token: "tok1"},
	}
	if got := selectAgentGitHubToken(tokens, "octo/repo.git"); got != "tok1" {
		t.Fatalf("got %q", got)
	}
}

func TestSelectAgentGitHubToken_NoCoverReturnsEmpty(t *testing.T) {
	tokens := []agentGitHubBrokerToken{
		{Owner: "octo", Repos: []string{"repo"}, Token: "tok1"},
	}
	if got := selectAgentGitHubToken(tokens, "other/repo.git"); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
}

func TestSelectAgentGitHubToken_NoRepoFallsBack(t *testing.T) {
	tokens := []agentGitHubBrokerToken{
		{Owner: "octo", Repos: []string{"repo"}, Token: "tok1"},
	}
	if got := selectAgentGitHubToken(tokens, ""); got != "tok1" {
		t.Fatalf("got %q", got)
	}
}

func TestSelectAgentGitHubToken_EmptyTokens(t *testing.T) {
	if got := selectAgentGitHubToken(nil, "octo/repo"); got != "" {
		t.Fatalf("got %q", got)
	}
}

func newCredentialCmd(stdin string) (*cobra.Command, *bytes.Buffer) {
	cmd := &cobra.Command{}
	cmd.SetIn(strings.NewReader(stdin))
	out := &bytes.Buffer{}
	cmd.SetOut(out)
	cmd.SetErr(out)
	return cmd, out
}

func TestRunAgentGitHubCredential_NonGitHubHost_NoOutput(t *testing.T) {
	os.Setenv("MULTICA_TOKEN", "mat_test")
	defer os.Unsetenv("MULTICA_TOKEN")
	os.Setenv("MULTICA_SERVER_URL", "http://example")
	defer os.Unsetenv("MULTICA_SERVER_URL")

	cmd, out := newCredentialCmd("protocol=https\nhost=gitlab.com\npath=octo/repo\n\n")
	if err := runAgentGitHubCredential(cmd, []string{"get"}); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("expected no output, got %q", out.String())
	}
}

func TestRunAgentGitHubCredential_MissingToken_Error(t *testing.T) {
	os.Unsetenv("MULTICA_TOKEN")
	os.Setenv("MULTICA_SERVER_URL", "http://example")
	defer os.Unsetenv("MULTICA_SERVER_URL")

	cmd, _ := newCredentialCmd("protocol=https\nhost=github.com\npath=octo/repo\n\n")
	if err := runAgentGitHubCredential(cmd, []string{"get"}); err == nil || !strings.Contains(err.Error(), "MULTICA_TOKEN") {
		t.Fatalf("expected MULTICA_TOKEN error, got %v", err)
	}
}
