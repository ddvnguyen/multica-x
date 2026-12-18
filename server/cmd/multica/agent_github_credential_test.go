package main

import (
	"testing"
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