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

func TestParseAgentGitHubExpiry(t *testing.T) {
	if _, ok := parseAgentGitHubExpiry("2099-01-01T00:00:00Z"); !ok {
		t.Fatal("expected ok")
	}
	if _, ok := parseAgentGitHubExpiry(""); ok {
		t.Fatal("expected false")
	}
}