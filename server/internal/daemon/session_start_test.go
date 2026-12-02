package daemon

// S1 (M-667) decision-table tests for the unified session gate. Every row of
// the table in session_start.go's doc comment gets one case: pinned bypass,
// the always_resume off-switch, always_new, idle expiry, the 264K context
// ceiling, the Role model-switch guard, and the dsh cold-seed preservation.

import (
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

func TestDecideSessionStart(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const priorID = "sess-prior"
	reachable := func(dshSessionCandidate) bool { return true }
	unreachable := func(dshSessionCandidate) bool { return false }

	base := func() sessionStartInput {
		return sessionStartInput{
			Now:                now,
			Cfg:                defaultSessionGateConfig(),
			Provider:           "claude",
			Model:              "claude-opus-5-5",
			PriorSessionID:     priorID,
			PriorEndedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
			PriorWorkDir:       "/work/one",
			PriorContextTokens: 120000,
			PriorModel:         "claude-opus-5-5",
			Reachable:          reachable,
		}
	}

	cases := []struct {
		name        string
		mutate      func(*sessionStartInput)
		wantVerdict string
		wantResume  string
		wantReason  string
	}{
		{
			name:        "warm session resumes",
			mutate:      func(*sessionStartInput) {},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
			wantReason:  "warm:",
		},
		{
			name: "no prior session is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorSessionID = ""
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "no prior session",
		},
		{
			name: "pinned park bypasses age and ceiling",
			mutate: func(in *sessionStartInput) {
				in.PriorPinned = true
				in.PriorEndedAt = ""
				in.PriorContextTokens = 500000
				in.PriorModel = "other-model"
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
			wantReason:  "pinned:",
		},
		{
			name: "pinned but unreachable is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorPinned = true
				in.Reachable = unreachable
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "pinned:",
		},
		{
			name: "always_resume off-switch resumes a cold oversized session",
			mutate: func(in *sessionStartInput) {
				in.Cfg.Policy = sessionGateAlwaysResume
				in.PriorEndedAt = now.Add(-3 * time.Hour).Format(time.RFC3339)
				in.PriorContextTokens = 500000
				in.PriorModel = "other-model"
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
			wantReason:  "policy always_resume",
		},
		{
			name: "always_resume unreachable is fresh",
			mutate: func(in *sessionStartInput) {
				in.Cfg.Policy = sessionGateAlwaysResume
				in.Reachable = unreachable
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "policy always_resume:",
		},
		{
			name: "always_new never resumes",
			mutate: func(in *sessionStartInput) {
				in.Cfg.Policy = sessionGateAlwaysNew
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "policy always_new",
		},
		{
			name: "unknown end time is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorEndedAt = ""
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "end time unknown",
		},
		{
			name: "idle past 60m is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorEndedAt = now.Add(-61 * time.Minute).Format(time.RFC3339)
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "cold:",
		},
		{
			name: "idle exactly at the boundary resumes",
			mutate: func(in *sessionStartInput) {
				in.PriorEndedAt = now.Add(-60 * time.Minute).Format(time.RFC3339)
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
		},
		{
			name: "context at 264K ceiling is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorContextTokens = 264000
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "ceiling",
		},
		{
			name: "context above ceiling is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorContextTokens = 400000
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "ceiling",
		},
		{
			name: "unknown context skips the ceiling",
			mutate: func(in *sessionStartInput) {
				in.PriorContextTokens = 0
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
		},
		{
			name: "Role same-runtime model switch is fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorModel = "claude-sonnet-5-5"
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "model switched",
		},
		{
			name: "unknown prior model keeps pre-S1 resume",
			mutate: func(in *sessionStartInput) {
				in.PriorModel = ""
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
		},
		{
			name: "unreachable store is fresh",
			mutate: func(in *sessionStartInput) {
				in.Reachable = unreachable
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "not reachable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.mutate(&in)
			plan := decideSessionStart(in)
			if plan.Verdict != tc.wantVerdict {
				t.Fatalf("verdict = %q, want %q (reason %q)", plan.Verdict, tc.wantVerdict, plan.Reason)
			}
			if plan.ResumeSessionID != tc.wantResume {
				t.Fatalf("resume = %q, want %q (reason %q)", plan.ResumeSessionID, tc.wantResume, plan.Reason)
			}
			if tc.wantReason != "" && !strings.Contains(plan.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want substring %q", plan.Reason, tc.wantReason)
			}
		})
	}
}

func TestSessionGatePolicyFromEnv(t *testing.T) {
	// M-684 S2: only a value that names a policy is an override, because the
	// server-resolved policy is otherwise in force. An empty or misspelt value
	// must therefore report "no override" rather than silently picking the
	// built-in and discarding the claim's setting.
	if got, ok := sessionGatePolicyFromEnv(""); ok {
		t.Fatalf("empty = %q, override = true, want no override", got)
	}
	if got, ok := sessionGatePolicyFromEnv("always_resume"); !ok || got != sessionGateAlwaysResume {
		t.Fatalf("always_resume = %q, override = %v", got, ok)
	}
	if got, ok := sessionGatePolicyFromEnv(" always_new "); !ok || got != sessionGateAlwaysNew {
		t.Fatalf("always_new = %q, override = %v", got, ok)
	}
	// resume_within_window is S1's own gate. Naming it locally has to count as
	// an override, otherwise a server-side always_new/always_resume could not
	// be undone on this daemon at all.
	if got, ok := sessionGatePolicyFromEnv("resume_within_window"); !ok || got != sessionGateResumeWithinWindow {
		t.Fatalf("resume_within_window = %q, override = %v, want an override", got, ok)
	}
	if got, ok := sessionGatePolicyFromEnv("bogus"); ok {
		t.Fatalf("bogus = %q, override = true, want no override", got)
	}
}

// resume_max_idle_minutes 0 means "never resume unpinned". A clock that reads a
// little ahead clamps the age to 0, and 0 > 0 is false, so the window itself has
// to be rejected rather than compared.
func TestDecideSessionStartZeroResumeWindowIsFresh(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	cfg := defaultSessionGateConfig()
	cfg.ResumeMaxIdle = 0
	for name, endedAt := range map[string]time.Time{
		"just ended":  now.Add(-time.Minute),
		"clock ahead": now.Add(time.Minute),
	} {
		t.Run(name, func(t *testing.T) {
			plan := decideSessionStart(sessionStartInput{
				Now:            now,
				Cfg:            cfg,
				Provider:       "claude",
				Model:          "model-a",
				PriorSessionID: "sess-prior",
				PriorEndedAt:   endedAt.Format(time.RFC3339),
				PriorModel:     "model-a",
				Reachable:      func(dshSessionCandidate) bool { return true },
			})
			if plan.Verdict != dshSessionStartFresh {
				t.Fatalf("verdict = %q, want fresh (reason %q)", plan.Verdict, plan.Reason)
			}
			if !strings.Contains(plan.Reason, "resume window is 0") {
				t.Fatalf("reason = %q, want the zero window", plan.Reason)
			}
		})
	}
}

// M-684 S2: the claim's resolved policy supplies the gate's policy, resume
// window and context ceiling. A claim without one must read exactly as S1 did.
func TestSessionGateConfigForPolicy(t *testing.T) {
	if cfg := sessionGateConfigForPolicy(nil); cfg.Policy != sessionGateResumeWithinWindow ||
		cfg.ResumeMaxIdle != 60*time.Minute || cfg.ContextCeiling != 264000 {
		t.Fatalf("nil policy = %+v, want S1 built-ins", cfg)
	}

	alwaysNew := sessionpolicy.PolicyAlwaysNew
	idle := 15
	ceiling := int64(150000)
	cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{
		Policy:               &alwaysNew,
		ResumeMaxIdleMinutes: &idle,
		ContextCeilingTokens: &ceiling,
	})
	if cfg.Policy != sessionGateAlwaysNew {
		t.Fatalf("policy = %q", cfg.Policy)
	}
	if cfg.ResumeMaxIdle != 15*time.Minute {
		t.Fatalf("idle = %s", cfg.ResumeMaxIdle)
	}
	if cfg.ContextCeiling != 150000 {
		t.Fatalf("ceiling = %d", cfg.ContextCeiling)
	}

	// fork_on_new_thread has no fork in the daemon yet (S3/M-669), so it must
	// read as resume-within-window rather than quietly changing what resumes.
	fork := sessionpolicy.PolicyForkOnNewThread
	if cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{Policy: &fork}); cfg.Policy != sessionGateResumeWithinWindow {
		t.Fatalf("fork policy = %q, want resume_within_window in S2", cfg.Policy)
	}

	// A value a newer server invents must degrade to the built-in, not to a
	// behaviour nobody chose.
	bogus := "some_future_policy"
	if cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{Policy: &bogus}); cfg.Policy != sessionGateResumeWithinWindow {
		t.Fatalf("unknown policy = %q", cfg.Policy)
	}
}

func TestApplyUnifiedOverridesKeepsDshSeed(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// A cold dsh candidate with a fresh summary beside it: the dsh decision
	// seeds, and the unified overrides must not downgrade a seeded fork —
	// a seed carries text, not a provider cache.
	priorEnded := now.Add(-2 * time.Hour)
	store := map[string]dshSessionSummaryRecord{
		"sess-prior": {Summary: "Did the parser.", MadeAt: priorEnded.Add(time.Minute), ParentSession: "sess-prior"},
	}
	in := sessionStartInput{
		Now:                now,
		Cfg:                defaultSessionGateConfig(),
		Provider:           "dsh",
		Model:              "model-a",
		PriorSessionID:     "sess-prior",
		PriorEndedAt:       priorEnded.Format(time.RFC3339),
		PriorWorkDir:       "/work/one",
		PriorModel:         "model-b", // switched: would force fresh on a resume
		PriorContextTokens: 500000,    // oversized: would force fresh on a resume
		DshSeed: &dshSessionStartInput{
			Now: now,
			Cfg: DshSummaryConfig{Enabled: true, TTL: time.Hour, Margin: 15 * time.Minute},
			ReadSummary: func(c dshSessionCandidate) (dshSessionSummaryRecord, bool) {
				rec, ok := store[c.SessionID]
				return rec, ok
			},
		},
		Reachable: func(dshSessionCandidate) bool { return true },
	}
	plan := decideSessionStart(in)
	if plan.Verdict != dshSessionStartSeededPrefix+"sess-prior" {
		t.Fatalf("verdict = %q, want seeded fork (reason %q)", plan.Verdict, plan.Reason)
	}
	if plan.ForkParent != "sess-prior" {
		t.Fatalf("fork parent = %q", plan.ForkParent)
	}
}

func TestApplyUnifiedOverridesForcesFreshOnDshResume(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	// A warm dsh candidate on a switched model: the dsh decision resumes,
	// the unified model guard forces fresh.
	in := sessionStartInput{
		Now:            now,
		Cfg:            defaultSessionGateConfig(),
		Provider:       "dsh",
		Model:          "model-b",
		PriorSessionID: "sess-prior",
		PriorEndedAt:   now.Add(-10 * time.Minute).Format(time.RFC3339),
		PriorWorkDir:   "/work/one",
		PriorModel:     "model-a",
		DshSeed: &dshSessionStartInput{
			Now: now,
			Cfg: DshSummaryConfig{Enabled: true, TTL: time.Hour, Margin: 15 * time.Minute},
			ReadSummary: func(dshSessionCandidate) (dshSessionSummaryRecord, bool) {
				return dshSessionSummaryRecord{}, false
			},
		},
		Reachable: func(dshSessionCandidate) bool { return true },
	}
	plan := decideSessionStart(in)
	if plan.Verdict != dshSessionStartFresh {
		t.Fatalf("verdict = %q, want fresh (reason %q)", plan.Verdict, plan.Reason)
	}
	if !strings.Contains(plan.Reason, "model switched") {
		t.Fatalf("reason = %q", plan.Reason)
	}
}
