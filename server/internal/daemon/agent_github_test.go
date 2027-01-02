package daemon

import (
	"testing"
	"time"
)

func TestAgentGitHubRefreshDelay(t *testing.T) {
	now := time.Now()
	// expiry far in future
	d := agentGitHubRefreshDelay(now.Add(2*time.Hour), now)
	if d < agentGitHubMinRefreshDelay {
		t.Fatalf("delay too small: %v", d)
	}
	// expiry soon
	d2 := agentGitHubRefreshDelay(now.Add(30*time.Second), now)
	if d2 != agentGitHubMinRefreshDelay {
		t.Fatalf("expected min delay, got %v", d2)
	}
}

func TestAgentGitHubAuthorName(t *testing.T) {
	if got := agentGitHubAuthorName("Builder"); got != "Builder (mmx)" {
		t.Fatalf("got %q", got)
	}
	if got := agentGitHubAuthorName(""); got != "Multica Agent (mmx)" {
		t.Fatalf("got %q", got)
	}
}

func TestScrubAgentGitHubTokenEnv(t *testing.T) {
	t.Setenv("GH_TOKEN", "secret")
	t.Setenv("GITHUB_ENTERPRISE_TOKEN", "secret2")
	env := map[string]string{"GITHUB_TOKEN": "existing", "OTHER": "x"}
	scrubAgentGitHubTokenEnv(env)
	if env["GH_TOKEN"] != "" {
		t.Fatalf("GH_TOKEN not scrubbed: %q", env["GH_TOKEN"])
	}
	if env["GITHUB_TOKEN"] != "" {
		t.Fatalf("GITHUB_TOKEN not scrubbed: %q", env["GITHUB_TOKEN"])
	}
	if env["GITHUB_ENTERPRISE_TOKEN"] != "" {
		t.Fatalf("ENTERPRISE not scrubbed: %q", env["GITHUB_ENTERPRISE_TOKEN"])
	}
	if env["OTHER"] != "x" {
		t.Fatalf("OTHER changed: %q", env["OTHER"])
	}
}

func TestParseAgentGitHubExpiry(t *testing.T) {
	if _, ok := parseAgentGitHubExpiry("2099-01-01T00:00:00Z"); !ok {
		t.Fatal("expected ok")
	}
	if _, ok := parseAgentGitHubExpiry(""); ok {
		t.Fatal("expected false")
	}
}
