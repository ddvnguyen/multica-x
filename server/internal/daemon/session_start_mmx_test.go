package daemon

import (
	"strings"
	"testing"
	"time"
)

// Rec 1 (M-1059): the server offers a warm linked parent/child session through
// PriorForkParent* for every SessionForkSupported provider when the task has
// no session of its own. The daemon side is unchanged: the existing thread
// fork lane (decideWarmFork) must accept the linked parent when warm and
// degrade to fresh when cold, model-switched or over the context ceiling.
func TestSessionStartLinkedParentWarmFork(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	const linkedParentID = "sess-linked-parent"

	base := func(provider string) sessionStartInput {
		cfg := defaultSessionGateConfig()
		cfg.Scope = sessionGateScopeThread
		cfg.Policy = sessionGateForkOnNewThread
		cfg.ForkWhenWarm = true
		cfg.ForkMaxIdle = 15 * time.Minute
		return sessionStartInput{
			Now:                     now,
			Cfg:                     cfg,
			Provider:                provider,
			Model:                   "claude-opus-5-5",
			ForkParentSessionID:     linkedParentID,
			ForkParentEndedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
			ForkParentWorkDir:       "/work/linked",
			ForkParentContextTokens: 120000,
			ForkParentModel:         "claude-opus-5-5",
			ForkSupported:           true,
			ForkReachable:           true,
			Reachable:               func(dshSessionCandidate) bool { return true },
		}
	}

	for _, provider := range []string{"claude", "codex", "opencode", "pi"} {
		provider := provider
		t.Run(provider, func(t *testing.T) {
			t.Parallel()

			warm := decideSessionStart(base(provider))
			if warm.Verdict != sessionStartForkedWarm {
				t.Fatalf("warm linked parent verdict = %q, want %q (reason %q)", warm.Verdict, sessionStartForkedWarm, warm.Reason)
			}
			if warm.ForkParent != linkedParentID {
				t.Fatalf("fork parent = %q, want %q", warm.ForkParent, linkedParentID)
			}
			if warm.ResumeSessionID != "" {
				t.Fatalf("resume = %q, want none for a linked-parent fork", warm.ResumeSessionID)
			}

			cold := base(provider)
			cold.ForkParentEndedAt = now.Add(-16 * time.Minute).Format(time.RFC3339)
			if plan := decideSessionStart(cold); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "cold parent") {
				t.Fatalf("cold linked parent = (%q, %q), want fresh with cold parent", plan.Verdict, plan.Reason)
			}

			switched := base(provider)
			switched.ForkParentModel = "claude-sonnet-5-5"
			if plan := decideSessionStart(switched); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "model switched") {
				t.Fatalf("model-switched linked parent = (%q, %q), want fresh with model switched", plan.Verdict, plan.Reason)
			}

			overCeiling := base(provider)
			overCeiling.Cfg.ContextCeiling = 120000
			if plan := decideSessionStart(overCeiling); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "at/above ceiling") {
				t.Fatalf("over-ceiling linked parent = (%q, %q), want fresh at/above ceiling", plan.Verdict, plan.Reason)
			}
		})
	}
}
