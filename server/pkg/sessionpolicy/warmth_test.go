package sessionpolicy

import (
	"strings"
	"testing"
	"time"
)

// The warmth contract (M-1009): one table for the daemon gate and the
// server's warm-affinity stamp, with reachability left to the caller.
func TestCanonicalModelID(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"  DSH-OpenCode-Go/Qwen3-Preview ", "qwen3-preview"},
		{"gateway.example/anthropic/claude-opus-5", "claude-opus-5"},
		{"Claude-Opus-5", "claude-opus-5"},
		{"", ""},
		{"provider/", ""},
	} {
		if got := CanonicalModelID(tc.in); got != tc.want {
			t.Errorf("CanonicalModelID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestEvaluateWarmth(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	basePolicy := func() Policy {
		return Policy{
			Policy:               ptr(PolicyResumeWithinWindow),
			ResumeMaxIdleMinutes: ptr(60),
			ContextCeilingTokens: ptr(int64(264000)),
		}
	}
	base := func() WarmthInput {
		return WarmthInput{
			Policy:        basePolicy(),
			Now:           now,
			EndedAt:       now.Add(-10 * time.Minute),
			ContextTokens: 120000,
			PriorModel:    "qwen3-preview",
			Model:         "qwen3-preview",
		}
	}

	cases := []struct {
		name       string
		mutate     func(*WarmthInput)
		wantWarm   bool
		wantReason string
	}{
		{
			name:       "warm within the window",
			mutate:     func(*WarmthInput) {},
			wantWarm:   true,
			wantReason: "warm: idle 10m0s <= 1h0m0s",
		},
		{
			name: "pinned bypasses policy, age, ceiling and model",
			mutate: func(in *WarmthInput) {
				in.Pinned = true
				in.Policy.Policy = ptr(PolicyAlwaysNew)
				in.EndedAt = time.Time{}
				in.ContextTokens = 900000
				in.PriorModel = "other-model"
			},
			wantWarm:   true,
			wantReason: "pinned: answering the run that parked here",
		},
		{
			name: "always_new is cold",
			mutate: func(in *WarmthInput) {
				in.Policy.Policy = ptr(PolicyAlwaysNew)
			},
			wantWarm:   false,
			wantReason: "policy always_new",
		},
		{
			name: "always_resume is warm even cold, oversized and switched",
			mutate: func(in *WarmthInput) {
				in.Policy.Policy = ptr(PolicyAlwaysResume)
				in.EndedAt = now.Add(-3 * time.Hour)
				in.ContextTokens = 900000
				in.PriorModel = "other-model"
			},
			wantWarm:   true,
			wantReason: "policy always_resume",
		},
		{
			// The provider prefix is not a model switch: qualification may
			// promote either side, and the canonical compare absorbs it.
			name: "provider-prefixed prior model matches the bare model",
			mutate: func(in *WarmthInput) {
				in.PriorModel = "dsh-opencode-go/Qwen3-Preview"
				in.Model = "qwen3-preview"
			},
			wantWarm:   true,
			wantReason: "warm:",
		},
		{
			name: "canonical model switch is cold",
			mutate: func(in *WarmthInput) {
				in.PriorModel = "dsh-opencode-go/Qwen3-Preview"
				in.Model = "other-model"
			},
			wantWarm:   false,
			wantReason: "fresh: model switched from dsh-opencode-go/Qwen3-Preview to other-model",
		},
		{
			name: "unknown prior model does not force fresh",
			mutate: func(in *WarmthInput) {
				in.PriorModel = ""
			},
			wantWarm:   true,
			wantReason: "warm:",
		},
		{
			name: "zero resume window is cold even just-ended",
			mutate: func(in *WarmthInput) {
				in.Policy.ResumeMaxIdleMinutes = ptr(0)
				in.EndedAt = now
			},
			wantWarm:   false,
			wantReason: "cold: resume window is 0 (resume_max_idle_minutes 0)",
		},
		{
			name: "idle 50m inside a 60m window is warm",
			mutate: func(in *WarmthInput) {
				in.EndedAt = now.Add(-50 * time.Minute)
			},
			wantWarm:   true,
			wantReason: "warm: idle 50m0s <= 1h0m0s",
		},
		{
			name: "idle exactly at the window is warm",
			mutate: func(in *WarmthInput) {
				in.EndedAt = now.Add(-60 * time.Minute)
			},
			wantWarm:   true,
			wantReason: "warm: idle 1h0m0s <= 1h0m0s",
		},
		{
			name: "idle past the window is cold",
			mutate: func(in *WarmthInput) {
				in.EndedAt = now.Add(-61 * time.Minute)
			},
			wantWarm:   false,
			wantReason: "cold: idle 1h1m0s > 1h0m0s",
		},
		{
			name: "context at the ceiling is cold",
			mutate: func(in *WarmthInput) {
				in.ContextTokens = 264000
			},
			wantWarm:   false,
			wantReason: "fresh: context 264000 at/above ceiling 264000",
		},
		{
			name: "context just below the ceiling is warm",
			mutate: func(in *WarmthInput) {
				in.ContextTokens = 263999
			},
			wantWarm:   true,
			wantReason: "warm:",
		},
		{
			name: "unknown context skips the ceiling",
			mutate: func(in *WarmthInput) {
				in.ContextTokens = 0
			},
			wantWarm:   true,
			wantReason: "warm:",
		},
		{
			name: "unknown end time is cold when not resumable",
			mutate: func(in *WarmthInput) {
				in.EndedAt = time.Time{}
			},
			wantWarm:   false,
			wantReason: "no end time: cache warmth unknown",
		},
		{
			name: "unknown end time is age zero when resumable",
			mutate: func(in *WarmthInput) {
				in.EndedAt = time.Time{}
				in.EndUnknownResumable = true
			},
			wantWarm:   true,
			wantReason: "warm: idle 0s <= 1h0m0s",
		},
		{
			name: "future end time clamps to age zero",
			mutate: func(in *WarmthInput) {
				in.EndedAt = now.Add(time.Minute)
			},
			wantWarm:   true,
			wantReason: "warm: idle 0s <= 1h0m0s",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.mutate(&in)
			got := EvaluateWarmth(in)
			if got.Warm != tc.wantWarm {
				t.Fatalf("Warm = %v, want %v (reason %q)", got.Warm, tc.wantWarm, got.Reason)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want substring %q", got.Reason, tc.wantReason)
			}
			if got.Window != in.Policy.ResumeMaxIdle() {
				t.Fatalf("Window = %s, want %s", got.Window, in.Policy.ResumeMaxIdle())
			}
		})
	}
}
