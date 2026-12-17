package daemon

// S1 (M-667) decision-table tests for the unified session gate. Every row of
// the table in session_start.go's doc comment gets one case: pinned bypass,
// the always_resume off-switch, always_new, idle expiry, the 264K context
// ceiling, the Role model-switch guard, and the dsh cold-seed preservation.

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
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
			wantReason:  "cache warmth unknown",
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
			name: "provider-prefixed prior model is not a switch",
			mutate: func(in *sessionStartInput) {
				in.PriorModel = "dsh-opencode-go/Claude-Opus-5-5"
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  priorID,
			wantReason:  "warm:",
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

	// fork_on_new_thread is S3's policy: it must reach the gate as itself,
	// with the fork controls, and never change what an issue-scoped run
	// resumes.
	fork := sessionpolicy.PolicyForkOnNewThread
	warm := true
	forkIdle := 15
	forkCfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{
		Policy:             &fork,
		ForkWhenWarm:       &warm,
		ForkMaxIdleMinutes: &forkIdle,
	})
	if forkCfg.Policy != sessionGateForkOnNewThread {
		t.Fatalf("fork policy = %q", forkCfg.Policy)
	}
	if forkCfg.Scope != sessionGateScopeIssue {
		t.Fatalf("fork scope = %q, want issue", forkCfg.Scope)
	}
	if !forkCfg.ForkWhenWarm {
		t.Fatal("fork_when_warm not carried")
	}
	if forkCfg.ForkMaxIdle != 15*time.Minute {
		t.Fatalf("fork idle = %s", forkCfg.ForkMaxIdle)
	}

	// Scope = thread must select the thread lookup key; an unset scope keeps
	// the issue key S1 shipped with.
	thread := sessionpolicy.ScopeThread
	if cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{Scope: &thread}); cfg.Scope != sessionGateScopeThread {
		t.Fatalf("thread scope = %q", cfg.Scope)
	}
	if cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{}); cfg.Scope != sessionGateScopeIssue {
		t.Fatalf("unset scope = %q, want issue", cfg.Scope)
	}

	// A value a newer server invents must degrade to the built-in, not to a
	// behaviour nobody chose.
	bogus := "some_future_policy"
	if cfg := sessionGateConfigForPolicy(&sessionpolicy.Policy{Policy: &bogus}); cfg.Policy != sessionGateResumeWithinWindow {
		t.Fatalf("unknown policy = %q", cfg.Policy)
	}
}

// M-1008 backward compat: a claim from an older server carries the built-in
// 264000 ceiling with no model awareness; the daemon re-derives the family
// default for gemini/codex models, while any explicit non-built-in ceiling
// (including a genuine 280000) passes through untouched.
func TestSessionGateConfigForPolicyModel(t *testing.T) {
	legacy := sessionpolicy.Merge(nil, nil)
	if cfg := sessionGateConfigForPolicyModel(&legacy, "antigravity", "gemini-4-hydrogen-high"); cfg.ContextCeiling != 850000 {
		t.Fatalf("legacy gemini ceiling = %d, want 850000", cfg.ContextCeiling)
	}
	if cfg := sessionGateConfigForPolicyModel(&legacy, "codex", "gpt-5-codex"); cfg.ContextCeiling != 340000 {
		t.Fatalf("legacy codex ceiling = %d, want 340000", cfg.ContextCeiling)
	}
	genuine := int64(280000)
	cfg := sessionGateConfigForPolicyModel(&sessionpolicy.Policy{ContextCeilingTokens: &genuine}, "antigravity", "gemini-4-hydrogen-high")
	if cfg.ContextCeiling != 280000 {
		t.Fatalf("genuine 280k ceiling = %d, want 280000 (honored)", cfg.ContextCeiling)
	}
	// The M-1004 shape end to end: 454115 tokens on gemini resumes warm under
	// the family ceiling.
	now := time.Now()
	plan := decideSessionStart(sessionStartInput{
		Now:                now,
		Cfg:                sessionGateConfigForPolicyModel(&legacy, "antigravity", "gemini-4-hydrogen-high"),
		Provider:           "antigravity",
		Model:              "gemini-4-hydrogen-high",
		PriorSessionID:     "sess-1",
		PriorEndedAt:       now.Add(-3 * time.Minute).Format(time.RFC3339),
		PriorContextTokens: 454115,
		PriorModel:         "gemini-4-hydrogen-high",
	})
	if plan.Verdict != dshSessionStartResumed {
		t.Fatalf("454115 on gemini verdict = %q (%s), want resumed warm", plan.Verdict, plan.Reason)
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

// S3 (M-669): thread scope and warm-only fork. Every row of the fork table in
// session_start.go gets one case, plus the thread-session table, so a cold,
// oversized, model-switched, unreachable or unsupported fork can never be
// silently used.
func TestDecideThreadForkSessionStart(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	const (
		threadID = "sess-thread"
		parentID = "sess-parent"
	)
	reachable := func(dshSessionCandidate) bool { return true }
	unreachable := func(dshSessionCandidate) bool { return false }

	base := func() sessionStartInput {
		cfg := defaultSessionGateConfig()
		cfg.Scope = sessionGateScopeThread
		cfg.Policy = sessionGateForkOnNewThread
		cfg.ForkWhenWarm = true
		cfg.ForkMaxIdle = 15 * time.Minute
		return sessionStartInput{
			Now:                     now,
			Cfg:                     cfg,
			Provider:                "claude",
			Model:                   "claude-opus-5-5",
			ForkParentSessionID:     parentID,
			ForkParentEndedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
			ForkParentWorkDir:       "/work/one",
			ForkParentContextTokens: 120000,
			ForkParentModel:         "claude-opus-5-5",
			ForkSupported:           true,
			ForkReachable:           true,
			Reachable:               reachable,
		}
	}

	cases := []struct {
		name        string
		mutate      func(*sessionStartInput)
		wantVerdict string
		wantResume  string
		wantFork    string
		wantReason  string
	}{
		{
			name:        "warm parent forks",
			mutate:      func(*sessionStartInput) {},
			wantVerdict: sessionStartForkedWarm,
			wantFork:    parentID,
			wantReason:  "forked warm:",
		},
		{
			name: "cold parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkParentEndedAt = now.Add(-16 * time.Minute).Format(time.RFC3339)
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "cold parent:",
		},
		{
			name: "parent idle exactly at the bound forks",
			mutate: func(in *sessionStartInput) {
				in.ForkParentEndedAt = now.Add(-15 * time.Minute).Format(time.RFC3339)
			},
			wantVerdict: sessionStartForkedWarm,
			wantFork:    parentID,
		},
		{
			name: "model-switched parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkParentModel = "claude-sonnet-5-5"
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "model switched",
		},
		{
			name: "oversized parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkParentContextTokens = 264000
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "at/above ceiling",
		},
		{
			name: "unknown parent end starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkParentEndedAt = ""
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "parent end time unknown",
		},
		{
			name: "unreachable parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkReachable = false
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "parent session store not reachable",
		},
		{
			name: "unsupported harness degrades to fresh",
			mutate: func(in *sessionStartInput) {
				in.Provider = "omp"
				in.ForkSupported = false
			},
			wantVerdict: sessionStartFreshForkUnsupported,
			wantReason:  "fork unsupported",
		},
		{
			name: "fork_when_warm disabled starts fresh",
			mutate: func(in *sessionStartInput) {
				in.Cfg.ForkWhenWarm = false
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "no warm parent to fork",
		},
		{
			name: "resume_within_window does not fork",
			mutate: func(in *sessionStartInput) {
				in.Cfg.Policy = sessionGateResumeWithinWindow
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "no warm parent to fork",
		},
		{
			name: "no fork parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.ForkParentSessionID = ""
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "no warm parent to fork",
		},
		{
			name: "zero fork window starts fresh",
			mutate: func(in *sessionStartInput) {
				in.Cfg.ForkMaxIdle = 0
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "fork window is 0",
		},
		{
			name: "warm thread session resumes instead of forking",
			mutate: func(in *sessionStartInput) {
				in.PriorSessionID = threadID
				in.PriorEndedAt = now.Add(-5 * time.Minute).Format(time.RFC3339)
				in.PriorWorkDir = "/work/one"
				in.PriorContextTokens = 100000
				in.PriorModel = "claude-opus-5-5"
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  threadID,
			wantReason:  "warm:",
		},
		{
			name: "cold thread session forks the warm parent",
			mutate: func(in *sessionStartInput) {
				in.PriorSessionID = threadID
				in.PriorEndedAt = now.Add(-90 * time.Minute).Format(time.RFC3339)
				in.PriorWorkDir = "/work/one"
				in.PriorModel = "claude-opus-5-5"
			},
			wantVerdict: sessionStartForkedWarm,
			wantFork:    parentID,
			wantReason:  "cold:",
		},
		{
			name: "cold thread session with no warm parent starts fresh",
			mutate: func(in *sessionStartInput) {
				in.PriorSessionID = threadID
				in.PriorEndedAt = now.Add(-90 * time.Minute).Format(time.RFC3339)
				in.PriorWorkDir = "/work/one"
				in.PriorModel = "claude-opus-5-5"
				in.ForkParentSessionID = ""
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "cold:",
		},
		{
			// An answered ask/plan rerun parks with no end time: only the
			// pin makes its thread session resumable.
			name: "pinned thread session resumes without an end time",
			mutate: func(in *sessionStartInput) {
				in.PriorSessionID = threadID
				in.PriorPinned = true
			},
			wantVerdict: dshSessionStartResumed,
			wantResume:  threadID,
		},
		{
			name: "always_new never forks",
			mutate: func(in *sessionStartInput) {
				in.Cfg.Policy = sessionGateAlwaysNew
			},
			wantVerdict: dshSessionStartFresh,
			wantReason:  "policy always_new",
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
			if plan.ForkParent != tc.wantFork {
				t.Fatalf("fork parent = %q, want %q (reason %q)", plan.ForkParent, tc.wantFork, plan.Reason)
			}
			if tc.wantReason != "" && !strings.Contains(plan.Reason, tc.wantReason) {
				t.Fatalf("reason = %q, want substring %q", plan.Reason, tc.wantReason)
			}
		})
	}

	// Unreachable is judged for the fork parent, not for the thread
	// candidate: the same closure returns resumeReachable for the resume lane,
	// which a new thread does not have.
	if plan := decideSessionStart(base()); plan.Verdict != sessionStartForkedWarm {
		t.Fatalf("verdict = %q, want forked warm", plan.Verdict)
	}
	unreachableCase := base()
	unreachableCase.Reachable = unreachable
	unreachableCase.ForkReachable = false
	if plan := decideSessionStart(unreachableCase); plan.Verdict != dshSessionStartFresh {
		t.Fatalf("verdict = %q, want fresh with an unreachable parent", plan.Verdict)
	}
}

// TestRejectedThreadSessionKeepsContinuityLoss pins that a thread which had a
// session, and cannot fork either, is not reported as a new thread: that mark
// would suppress the lost-continuity disclosure.
func TestRejectedThreadSessionKeepsContinuityLoss(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	cfg := defaultSessionGateConfig()
	cfg.Scope = sessionGateScopeThread
	cfg.Policy = sessionGateForkOnNewThread
	cfg.ForkWhenWarm = true
	for _, forkSupported := range []bool{true, false} {
		plan := decideSessionStart(sessionStartInput{
			Now:                 now,
			Cfg:                 cfg,
			Provider:            "claude",
			PriorSessionID:      "sess-thread",
			PriorEndedAt:        now.Add(-90 * time.Minute).Format(time.RFC3339),
			ForkParentSessionID: "sess-parent",
			ForkParentEndedAt:   now.Add(-90 * time.Minute).Format(time.RFC3339),
			ForkSupported:       forkSupported,
			ForkReachable:       true,
		})
		if plan.Verdict != dshSessionStartFresh || plan.NewThread || plan.Candidate.SessionID != "sess-thread" {
			t.Fatalf("fork supported=%v: plan = %+v, want the thread's own fresh verdict", forkSupported, plan)
		}
	}
}

// TestForkParentReachable pins that a fork parent is judged on its own store:
// Codex needs the parent's rollout, and Pi needs the parent's recorded cwd.
func TestForkParentReachable(t *testing.T) {
	workDir := t.TempDir()
	codexHome := t.TempDir()
	sessions := filepath.Join(codexHome, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(sessions, "rollout-2026-12-04T12-00-00-sess-present.jsonl")
	if err := os.WriteFile(rollout, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	piSession := filepath.Join(t.TempDir(), "parent.jsonl")
	header := `{"type":"session","cwd":"` + filepath.ToSlash(filepath.Join(workDir, "gone")) + `"}` + "\n"
	if err := os.WriteFile(piSession, []byte(header), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name           string
		provider       string
		parent         string
		parentWorkDir  string
		refusesMissing bool
		want           bool
	}{
		{name: "no parent", provider: "claude", parentWorkDir: workDir},
		{name: "claude same workdir", provider: "claude", parent: "sess", parentWorkDir: workDir, want: true},
		{name: "claude other workdir", provider: "claude", parent: "sess", parentWorkDir: t.TempDir()},
		{name: "codex rollout present", provider: "codex", parent: "sess-present", parentWorkDir: workDir, want: true},
		{name: "codex rollout missing", provider: "codex", parent: "sess-absent", parentWorkDir: workDir},
		{name: "pi parent cwd gone", provider: "pi", parent: piSession, refusesMissing: true},
		{name: "pi tolerant runtime", provider: "pi", parent: piSession, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := forkParentReachable(tc.provider, tc.parent, tc.parentWorkDir, workDir, codexHome, true, tc.refusesMissing, false)
			if got != tc.want {
				t.Fatalf("forkParentReachable = %v, want %v", got, tc.want)
			}
		})
	}
}

// M-1009: the gate must judge the qualified model, not the raw persisted
// id. resolveTaskModelSelection qualifies later for execution; the gate
// qualifies first with the same qualifyTaskModel, so a promotion
// (opencode-go/<id> to dsh-opencode-go/<id>) cannot read as a model switch
// against the prior session's qualified id.
func TestSessionStartModelQualificationPreGate(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	taskLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	loaded := false
	loadCatalog := func() (agent.Catalog, error) {
		loaded = true
		return agent.Catalog{Models: []agent.Model{
			{ID: "dsh-opencode-go/qwen3-preview", Provider: "DSH OpenCode Go"},
		}}, nil
	}

	qualified := qualifyTaskModel("dsh", "opencode-go/qwen3-preview", false, loadCatalog, taskLog)
	if !loaded {
		t.Fatal("qualifyTaskModel did not ask for the catalog for a provider-qualified runtime")
	}
	if qualified != "dsh-opencode-go/qwen3-preview" {
		t.Fatalf("qualified = %q, want dsh-opencode-go/qwen3-preview", qualified)
	}

	// A runtime that executes a bare id with no capability check pending
	// must not pay a catalog read at the gate either.
	loadedClaude := false
	got := qualifyTaskModel("claude", "claude-opus-5-5", false, func() (agent.Catalog, error) {
		loadedClaude = true
		return agent.Catalog{}, nil
	}, taskLog)
	if loadedClaude || got != "claude-opus-5-5" {
		t.Fatalf("claude qualification = %q (loaded=%v), want untouched without a catalog read", got, loadedClaude)
	}

	plan := decideSessionStart(sessionStartInput{
		Now:                now,
		Cfg:                defaultSessionGateConfig(),
		Provider:           "dsh",
		Model:              qualified,
		PriorSessionID:     "sess-prior",
		PriorEndedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
		PriorModel:         "dsh-opencode-go/qwen3-preview",
		PriorContextTokens: 120000,
		Reachable:          func(dshSessionCandidate) bool { return true },
	})
	if plan.Verdict != dshSessionStartResumed || plan.ResumeSessionID != "sess-prior" {
		t.Fatalf("verdict = %q resume = %q, want resumed sess-prior (reason %q)", plan.Verdict, plan.ResumeSessionID, plan.Reason)
	}
}

// M-1009: decideSessionStart seeds the dsh decision's resume window from
// the gate config, so a candidate idle 50m (past the 45m TTL-minus-margin
// summary window, inside the 60m resume window) resumes instead of
// seeding — the daemon and the server now stamp it the same way.
func TestDecideSessionStartSeedsDshResumeWindowFromGateConfig(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ended := now.Add(-50 * time.Minute)
	in := sessionStartInput{
		Now:                now,
		Cfg:                defaultSessionGateConfig(),
		Provider:           "dsh",
		Model:              "model-a",
		PriorSessionID:     "sess-prior",
		PriorEndedAt:       ended.Format(time.RFC3339),
		PriorWorkDir:       "/work/one",
		PriorModel:         "model-a",
		PriorContextTokens: 120000,
		DshSeed: &dshSessionStartInput{
			Cfg: DshSummaryConfig{Enabled: true, TTL: time.Hour, Margin: 15 * time.Minute},
			ReadSummary: func(c dshSessionCandidate) (dshSessionSummaryRecord, bool) {
				return dshSessionSummaryRecord{Summary: "Did the parser.", MadeAt: ended.Add(time.Minute), ParentSession: c.SessionID}, true
			},
		},
		Reachable: func(dshSessionCandidate) bool { return true },
	}
	plan := decideSessionStart(in)
	if plan.Verdict != dshSessionStartResumed || plan.ResumeSessionID != "sess-prior" {
		t.Fatalf("verdict = %q resume = %q, want resumed warm sess-prior (reason %q)", plan.Verdict, plan.ResumeSessionID, plan.Reason)
	}
	if plan.Window != time.Hour {
		t.Fatalf("window = %s, want the 60m resume window", plan.Window)
	}
}
