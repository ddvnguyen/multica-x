package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

func mmxTestUUID(b byte) pgtype.UUID {
	var u [16]byte
	u[15] = b
	return pgtype.UUID{Bytes: u, Valid: true}
}

func TestEvaluateAutopilotSessionReuse(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	rt1 := mmxTestUUID(1)
	rt2 := mmxTestUUID(2)
	pct := 50
	maxTurns := 8
	idle := 60
	scope := sessionpolicy.ScopeAutopilot
	policy := sessionpolicy.Policy{
		Scope:                &scope,
		ContextPctRotate:     &pct,
		MaxReuseTurns:        &maxTurns,
		ResumeMaxIdleMinutes: &idle,
	}

	healthy := func() *AutopilotSessionState {
		return &AutopilotSessionState{
			WorkspaceID:       mmxTestUUID(10),
			AgentID:           mmxTestUUID(20),
			SessionKey:        "group:orchestrator",
			SessionID:         "ses_warm",
			RuntimeID:         rt1,
			WorkDir:           "/mnt/workspace/orch",
			PriorModel:        "qwen4-35b-a3b",
			ReuseCount:        2,
			LastContextTokens: 40_000,
			LastEndedAt:       now.Add(-10 * time.Minute),
			LastStatus:        "completed",
			PromptFingerprint: "fp-v1",
		}
	}
	baseIn := func() AutopilotSessionEvalInput {
		return AutopilotSessionEvalInput{
			Now:                now,
			Policy:             policy,
			RuntimeID:          rt1,
			Model:              "qwen4-35b-a3b",
			ContextWindow:      200_000,
			CurrentFingerprint: "fp-v1",
			Provider:           "dsh",
		}
	}

	t.Run("warm reuse when healthy", func(t *testing.T) {
		got := EvaluateAutopilotSessionReuse(healthy(), baseIn())
		if !got.Reuse || got.PriorSessionID != "ses_warm" || got.ContextCeilingCap != 100_000 {
			t.Fatalf("unexpected decision: %+v", got)
		}
	})

	t.Run("rotate on context_pct_rotate", func(t *testing.T) {
		st := healthy()
		st.LastContextTokens = 100_000 // == 50% of 200k
		got := EvaluateAutopilotSessionReuse(st, baseIn())
		if got.Reuse || got.Reason != "context_pct_rotate" {
			t.Fatalf("got %+v, want rotate context_pct_rotate", got)
		}
	})

	t.Run("rotate on max_reuse_turns", func(t *testing.T) {
		st := healthy()
		st.ReuseCount = 8
		got := EvaluateAutopilotSessionReuse(st, baseIn())
		if got.Reuse || got.Reason != "max_reuse_turns" {
			t.Fatalf("got %+v, want rotate max_reuse_turns", got)
		}
	})

	t.Run("rotate on idle_timeout", func(t *testing.T) {
		st := healthy()
		st.LastEndedAt = now.Add(-61 * time.Minute)
		got := EvaluateAutopilotSessionReuse(st, baseIn())
		if got.Reuse || got.Reason != "idle_timeout" {
			t.Fatalf("got %+v, want rotate idle_timeout", got)
		}
	})

	t.Run("rotate on prior failure or lease expiry", func(t *testing.T) {
		for _, tc := range []struct {
			status string
			reason string
		}{
			{"failed", ""},
			{"completed", "lease_expired_no_extension"},
			{"cancelled", "timeout"},
			{"completed", "tool_error"},
		} {
			st := healthy()
			st.LastStatus = tc.status
			st.LastFailureReason = tc.reason
			got := EvaluateAutopilotSessionReuse(st, baseIn())
			if got.Reuse || got.Reason != "prior_unhealthy_outcome" {
				t.Fatalf("tc=%+v got %+v, want prior_unhealthy_outcome", tc, got)
			}
		}
	})

	t.Run("rotate on prompt fingerprint change", func(t *testing.T) {
		in := baseIn()
		in.CurrentFingerprint = "fp-v2"
		got := EvaluateAutopilotSessionReuse(healthy(), in)
		if got.Reuse || got.Reason != "prompt_fingerprint_changed" {
			t.Fatalf("got %+v, want prompt_fingerprint_changed", got)
		}
	})

	t.Run("rotate on fresh override", func(t *testing.T) {
		in := baseIn()
		in.OverrideMode = AutopilotOverrideFresh
		got := EvaluateAutopilotSessionReuse(healthy(), in)
		if got.Reuse || got.Reason != "fresh_override" {
			t.Fatalf("got %+v, want fresh_override", got)
		}
	})

	t.Run("rotate on runtime mismatch", func(t *testing.T) {
		in := baseIn()
		in.RuntimeID = rt2
		got := EvaluateAutopilotSessionReuse(healthy(), in)
		if got.Reuse || got.Reason != "runtime_mismatch" {
			t.Fatalf("got %+v, want runtime_mismatch", got)
		}
	})
}

func TestResolveAutopilotSessionKey(t *testing.T) {
	apID := mmxTestUUID(7)
	if got := ResolveAutopilotSessionKey(apID, false, nil); got == "" || got == "group:orchestrator" {
		t.Fatalf("default autopilot key = %q", got)
	}
	if got := ResolveAutopilotSessionKey(pgtype.UUID{}, true, nil); got != "group:orchestrator" {
		t.Fatalf("wake key = %q, want group:orchestrator", got)
	}
	if got := ResolveAutopilotSessionKey(apID, false, &AutopilotSessionOverride{Mode: AutopilotOverrideFresh}); got != "" {
		t.Fatalf("fresh key = %q, want empty", got)
	}
	if got := ResolveAutopilotSessionKey(apID, false, &AutopilotSessionOverride{Mode: AutopilotOverrideShared, SessionGroup: "orchestrator"}); got != "group:orchestrator" {
		t.Fatalf("shared key = %q, want group:orchestrator", got)
	}
}
