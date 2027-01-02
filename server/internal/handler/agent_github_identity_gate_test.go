package handler

import "testing"

func TestAgentGitHubIdentityEnabled(t *testing.T) {
	cases := []struct {
		name       string
		mmxEnabled bool
		mode       string
		want       bool
	}{
		{"no app", false, "", false},
		{"no app bot mode", false, AgentGitIdentityModeBot, false},
		{"app default mode", true, "", true},
		{"app host mode", true, AgentGitIdentityModeHost, true},
		{"app bot mode", true, AgentGitIdentityModeBot, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := agentGitHubIdentityEnabled(tc.mmxEnabled, tc.mode); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
