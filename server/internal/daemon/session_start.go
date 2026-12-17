package daemon

// S1 (M-667): the unified, provider-neutral session gate.
//
// dsh_session_start.go gated only dsh runs; every other harness resumed
// whatever GetLastTaskSession returned, unconditionally. This file generalizes
// that gate to all providers with three built-in controls (policy, resume
// window, context ceiling) plus the Role model-switch guard, wired at
// daemon.go's session-start site for every provider.
//
// S3 (M-669) adds two more controls: thread-scoped sessions (scope = thread,
// keyed by the triggering comment's thread) and warm-cache-only forking of the
// issue-level parent for a new thread.
//
// Decision table for the issue scope (first match wins):
//
//	prior session empty                                 → fresh (no prior session)
//	prior pinned (answered ask/plan)                    → resume if reachable, else fresh
//	policy = always_new                                → fresh
//	policy = always_resume                             → resume if reachable, else fresh
//	prior end time unknown                              → fresh (cannot judge warmth)
//	prior model known, differs from this run's model    → fresh (cold cache; Role tier switch)
//	prior idle longer than resume_max_idle_minutes      → fresh (cold)
//	prior context at/above context_ceiling_tokens      → fresh (oversized)
//	prior session store not reachable from here         → fresh
//	otherwise                                           → resumed warm
//
// Under the thread scope the same table judges the thread's own session first.
// When that verdict is not a resume, a new-thread fork of the issue-level
// parent is considered (policy fork_on_new_thread only):
//
//	fork parent empty                                   → fresh (no parent to fork)
//	harness has no native fork                          → fresh (fork unsupported)
//	fork_when_warm false                                → fresh
//	parent end time unknown                             → fresh
//	parent model known, differs from this run's model   → fresh
//	parent context at/above context_ceiling_tokens      → fresh
//	parent idle longer than fork_max_idle_minutes       → fresh (cold parent)
//	parent session store not reachable from here        → fresh
//	otherwise                                           → forked warm (new session id)
//
// Warm-only fork invariant: a cold or oversized parent is NEVER forked. A full
// cache write to copy dead history is exactly the cost the resume window
// exists to avoid.
import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// dsh keeps its cold summary seeder as a provider hook: after the unified
// gate, a dsh run whose verdict is fresh for staleness (cold, unknown end,
// oversized) still consults decideDshSessionStart, which may upgrade the
// verdict to a seeded fork. Policy (always_new), model-switch and pinned
// verdicts are final and never seed: a seed carries text, not cache, so a
// model switch does not invalidate it — but always_new is an explicit
// operator "no continuity" and a pinned run already resumed above.
//
// The gate runs on the server-resolved settings contract (M-684 S2): the
// claim carries effective_session_policy, already merged Agent > Runtime >
// built-ins, and supplies the policy, the scope, the resume window, the
// context ceiling and the fork controls. A claim without the field (an older
// server) keeps S1's built-ins (Owner decision 01a22817-b615): policy
// resume_within_window, issue scope, 60m window, 264000-token ceiling.
// MULTICA_SESSION_POLICY stays the local off-switch (always_resume restores
// legacy behaviour, always_new disables resume outright) and wins over the
// server setting when it names a policy.

// sessionGatePolicy names how the unified gate chooses a session.
type sessionGatePolicy string

// sessionGateScope names the session lookup key: the issue's session
// (one conversation per agent and issue) or the comment thread's (S3/M-669,
// one conversation per agent, issue and thread).
type sessionGateScope string

// sessionGatePolicyEnv reads the S1 daemon off-switch (MULTICA_SESSION_POLICY).
func sessionGatePolicyEnv() string { return strings.TrimSpace(os.Getenv("MULTICA_SESSION_POLICY")) }

const (
	// sessionGateResumeWithinWindow resumes a prior session only when it is
	// reachable, recent, small and on the same model. The S1 default.
	sessionGateResumeWithinWindow sessionGatePolicy = "resume_within_window"
	// sessionGateAlwaysNew never resumes: every run starts fresh. For
	// recurring/stateless sweeps whose history is pure cost.
	sessionGateAlwaysNew sessionGatePolicy = "always_new"
	// sessionGateAlwaysResume restores the pre-S1 legacy behaviour: resume
	// whatever the server hands over, when reachable. The instant rollback.
	sessionGateAlwaysResume sessionGatePolicy = "always_resume"
	// sessionGateForkOnNewThread resumes the thread's own session, and
	// forks the warm issue-level parent for a thread that has none
	// (S3/M-669). A cold or oversized parent still starts fresh.
	sessionGateForkOnNewThread sessionGatePolicy = "fork_on_new_thread"

	// sessionGateScopeIssue keys sessions by (agent, issue). The S1 default.
	sessionGateScopeIssue sessionGateScope = "issue"
	// sessionGateScopeThread keys sessions by (agent, issue, thread).
	sessionGateScopeThread sessionGateScope = "thread"
)

// Built-in S1 defaults. S2's resolved policy replaces these per run; they stay
// the fallback for a claim that carries no policy (an older server) and are
// the values the shared contract itself defaults to, so the two cannot drift.
const (
	// sessionGateDefaultResumeMaxIdle bounds how long an idle session may be
	// resumed. Independent of any cache-write TTL: a 5m write policy does not
	// imply a 5m resume cutoff.
	sessionGateDefaultResumeMaxIdle = sessionpolicy.DefaultResumeMaxIdleMinutes * time.Minute
	// sessionGateDefaultContextCeiling is the hard resume ceiling across all
	// harnesses (Owner decision 01a22817-b615): a session at or above this
	// size starts fresh.
	sessionGateDefaultContextCeiling = sessionpolicy.DefaultContextCeilingTokens
	// sessionGateDefaultForkMaxIdle is the built-in warmth bound for a fork
	// when the resolved policy names no cache-write TTL: the provider's short
	// write window (5m), so a fork can never pay for a cold cache write.
	sessionGateDefaultForkMaxIdle = sessionpolicy.DefaultForkMaxIdleMinutes * time.Minute
)

// sessionGateConfig is the resolved gate configuration. The server resolves it
// per (runtime, agent) from the typed settings contract and sends it on the
// claim as effective_session_policy; MULTICA_SESSION_POLICY remains the local
// off-switch.
type sessionGateConfig struct {
	Policy         sessionGatePolicy
	Scope          sessionGateScope
	ResumeMaxIdle  time.Duration
	ContextCeiling int64
	// ForkWhenWarm permits a new-thread run to fork a warm issue-level
	// parent instead of starting cold. Only fork_on_new_thread defaults it to
	// true (sessionpolicy.Merge); every other policy starts cold.
	ForkWhenWarm bool
	// ForkMaxIdle is the strict warmth bound for forking. It follows the
	// effective cache-write TTL (5m, or 60m for a 1h write), never the
	// resume window: the cache and the resume gate are independent settings.
	ForkMaxIdle time.Duration
}

// defaultSessionGateConfig returns the S1 built-ins.
func defaultSessionGateConfig() sessionGateConfig {
	return sessionGateConfig{
		Policy:         sessionGateResumeWithinWindow,
		Scope:          sessionGateScopeIssue,
		ResumeMaxIdle:  sessionGateDefaultResumeMaxIdle,
		ContextCeiling: sessionGateDefaultContextCeiling,
		ForkWhenWarm:   false,
		ForkMaxIdle:    sessionGateDefaultForkMaxIdle,
	}
}

// sessionGateConfigForPolicy turns the server-resolved policy into the gate's
// configuration. A nil policy (an older server that does not send the field)
// keeps the built-ins, which is exactly S1's behaviour.
func sessionGateConfigForPolicy(p *sessionpolicy.Policy) sessionGateConfig {
	cfg := defaultSessionGateConfig()
	if p == nil {
		return cfg
	}
	cfg.Policy = sessionGatePolicyFor(*p)
	cfg.ResumeMaxIdle = p.ResumeMaxIdle()
	cfg.ContextCeiling = p.ContextCeiling()
	cfg.ForkMaxIdle = p.ForkMaxIdle()
	cfg.ForkWhenWarm = p.ForkWhenWarm != nil && *p.ForkWhenWarm
	if p.ThreadScope() {
		cfg.Scope = sessionGateScopeThread
	}
	return cfg
}

// sessionGateConfigForPolicyModel is sessionGateConfigForPolicy plus the
// M-1008 backward-compat fallback: a claim from an older server carries the
// built-in 264000 ceiling with no model awareness, so a ceiling still equal
// to that built-in is re-derived from the provider/model family defaults
// (gemini 850000, codex 340000, ...). Any other ceiling — including a
// genuine 280000 — is explicit configuration and passes through untouched.
// A new server resolves the family ceiling itself; this only matters when
// the server predates ResolveEffective.
func sessionGateConfigForPolicyModel(p *sessionpolicy.Policy, provider, model string) sessionGateConfig {
	cfg := sessionGateConfigForPolicy(p)
	if cfg.ContextCeiling == sessionpolicy.DefaultContextCeilingTokens {
		cfg.ContextCeiling = sessionpolicy.ModelDefaultContextCeiling(provider, model, 0)
	}
	return cfg
}

// sessionGatePolicyFor maps the wire value onto the gate's policy. An unknown
// value (a newer server's new policy) keeps the built-in rather than guessing.
func sessionGatePolicyFor(p sessionpolicy.Policy) sessionGatePolicy {
	if p.Policy == nil {
		return sessionGateResumeWithinWindow
	}
	switch *p.Policy {
	case sessionpolicy.PolicyAlwaysNew:
		return sessionGateAlwaysNew
	case sessionpolicy.PolicyAlwaysResume:
		return sessionGateAlwaysResume
	case sessionpolicy.PolicyForkOnNewThread:
		return sessionGateForkOnNewThread
	default:
		return sessionGateResumeWithinWindow
	}
}

// sessionGatePolicyFromEnv reads the S1 daemon off-switch. The second result
// reports whether the variable named a policy at all: empty or unrecognised
// leaves the server-resolved policy in force, so a typo degrades to the
// setting rather than to a silent behaviour change.
//
// resume_within_window is accepted as an override too: it is the one value an
// operator sets to say "ignore whatever the server resolved, use S1's gate",
// and without it a server-side always_new/always_resume could not be undone
// locally at all.
func sessionGatePolicyFromEnv(raw string) (sessionGatePolicy, bool) {
	switch sessionGatePolicy(strings.TrimSpace(strings.ToLower(raw))) {
	case sessionGateAlwaysNew:
		return sessionGateAlwaysNew, true
	case sessionGateAlwaysResume:
		return sessionGateAlwaysResume, true
	case sessionGateResumeWithinWindow:
		return sessionGateResumeWithinWindow, true
	default:
		return "", false
	}
}

// sessionStartInput is every fact the unified gate reads. All of it is
// injected so the table is testable without a daemon, a clock, or a store.
type sessionStartInput struct {
	Now      time.Time
	Cfg      sessionGateConfig
	Provider string
	Model    string
	// Prior* is the same-issue candidate, straight off the claim payload.
	// Under scope = thread it is the same-thread candidate: the server
	// filters GetLastTaskSession by the triggering comment's thread.
	PriorSessionID     string
	PriorEndedAt       string
	PriorWorkDir       string
	PriorPinned        bool
	PriorContextTokens int64
	PriorModel         string
	// DshSeed carries the dsh-only inputs for the cold summary seeder hook.
	// Nil for every other provider, which never seeds.
	DshSeed *dshSessionStartInput
	// ForkParent* is the issue-level session a run on a NEW comment thread
	// may fork instead of starting cold (S3/M-669). The server supplies it
	// only under the thread scope, with the same resume guards it applies
	// to the thread lookup.
	ForkParentSessionID     string
	ForkParentEndedAt       string
	ForkParentWorkDir       string
	ForkParentContextTokens int64
	ForkParentModel         string
	// ForkSupported reports whether this run's harness has a verified native
	// fork (claude --fork-session, opencode session/fork, codex
	// thread/fork, pi --fork). False degrades the fork to fresh and says so
	// in the run row instead of forking a harness that cannot.
	ForkSupported bool
	// ForkReachable reports whether this run can reach the fork parent's
	// session store. Judged by the daemon with the same rules as
	// Reachable, but for the parent candidate, not the resume candidate.
	ForkReachable bool
	// Reachable reports whether this run can actually continue a candidate's
	// session. Nil means "assume reachable", the pre-S1 behaviour.
	Reachable func(candidate dshSessionCandidate) bool
}

// decideSessionStart runs the unified gate. It is pure: the clock, the config
// and the reachability probe all arrive in the input.
func decideSessionStart(in sessionStartInput) dshSessionStartPlan {
	// dsh keeps its own decision — including the linked-issue candidates and
	// the cold summary seeder — and the unified gate applies on top as
	// fresh-forcing overrides. Under the default policy with no model switch
	// and no oversized session the dsh verdict passes through unchanged, so
	// the 45m–60m idle band and every seeded fork behave exactly as before.
	// dsh's native seeded fork is its own S3-B2 contract, not this one, so
	// the thread scope and warm-only fork below never reach it: the claim's
	// PriorSessionID is whatever the scope resolved, and a seed (not a native
	// fork of an unseeded parent) is how dsh continues a new thread.
	if in.DshSeed != nil {
		seedIn := *in.DshSeed
		seedIn.PriorSessionID = in.PriorSessionID
		seedIn.PriorEndedAt = in.PriorEndedAt
		seedIn.PriorWorkDir = in.PriorWorkDir
		seedIn.PriorPinned = in.PriorPinned
		seedIn.Reachable = in.Reachable
		return applyUnifiedOverrides(in, decideDshSessionStart(seedIn))
	}
	return decideUnifiedSessionStart(in)
}

// applyUnifiedOverrides forces the S1 policy, model-switch and ceiling gates
// onto a dsh verdict. Only resumed-warm plans are narrowed: a seeded fork
// carries a text summary, not a provider cache, so neither a model switch
// nor an oversized history invalidates it. Pinned resumes are the human's
// explicit intent and bypass every gate except reachability, which the dsh
// decision already judged.
func applyUnifiedOverrides(in sessionStartInput, plan dshSessionStartPlan) dshSessionStartPlan {
	candidate := dshSessionCandidate{
		SessionID: in.PriorSessionID,
		EndedAt:   parseDshSessionEndedAt(in.PriorEndedAt),
		WorkDir:   in.PriorWorkDir,
	}
	if plan.Verdict == dshSessionStartResumed && in.PriorPinned && plan.Candidate.SessionID == in.PriorSessionID {
		return plan
	}
	if in.Cfg.Policy == sessionGateAlwaysNew && plan.Verdict != dshSessionStartFresh {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: plan.Candidate,
			Reason: "policy always_new"}
	}
	if in.Cfg.Policy == sessionGateAlwaysResume && plan.Verdict != dshSessionStartResumed {
		if in.Reachable != nil && !in.Reachable(candidate) {
			return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
				Reason: "policy always_resume: session store not reachable"}
		}
		return dshSessionStartPlan{Verdict: dshSessionStartResumed, Candidate: candidate,
			ResumeSessionID: candidate.SessionID,
			Reason:          "policy always_resume"}
	}
	if plan.Verdict != dshSessionStartResumed {
		return plan
	}
	if prior, current := strings.TrimSpace(in.PriorModel), strings.TrimSpace(in.Model); prior != "" && current != "" && prior != current {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: plan.Candidate,
			Age: plan.Age, Reason: fmt.Sprintf("fresh: model switched from %s to %s", prior, current)}
	}
	if in.PriorContextTokens > 0 && in.Cfg.ContextCeiling > 0 && in.PriorContextTokens >= in.Cfg.ContextCeiling {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: plan.Candidate,
			Age: plan.Age, Reason: fmt.Sprintf("fresh: context %d at/above ceiling %d", in.PriorContextTokens, in.Cfg.ContextCeiling)}
	}
	return plan
}

// decideUnifiedSessionStart runs the S1/S3 gate for every non-dsh provider.
func decideUnifiedSessionStart(in sessionStartInput) dshSessionStartPlan {
	if in.Cfg.Scope == sessionGateScopeThread {
		return decideThreadSessionStart(in)
	}
	return decideIssueSessionStart(in)
}

// decideIssueSessionStart judges the issue's own session: the S1 table,
// with no fork lane.
func decideIssueSessionStart(in sessionStartInput) dshSessionStartPlan {
	candidate := dshSessionCandidate{
		SessionID: in.PriorSessionID,
		EndedAt:   parseDshSessionEndedAt(in.PriorEndedAt),
		WorkDir:   in.PriorWorkDir,
	}
	if strings.TrimSpace(candidate.SessionID) == "" {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Reason: "no prior session"}
	}
	return decideResumeCandidate(in, candidate, in.PriorContextTokens, in.PriorModel, in.PriorPinned)
}

// decideThreadSessionStart judges a run under the thread scope (S3/M-669).
//
// The thread's own session continues THIS thread; the issue-level parent only
// seeds a fork when the thread's session cannot be resumed. A cold or
// oversized thread session never forks its own stale history: the warmth table
// below rejects that parent anyway. With neither candidate the run starts
// fresh, which for a new thread loses no conversation the user continued.
func decideThreadSessionStart(in sessionStartInput) dshSessionStartPlan {
	if threadID := strings.TrimSpace(in.PriorSessionID); threadID != "" {
		candidate := dshSessionCandidate{
			SessionID: threadID,
			EndedAt:   parseDshSessionEndedAt(in.PriorEndedAt),
			WorkDir:   in.PriorWorkDir,
		}
		plan := decideResumeCandidate(in, candidate, in.PriorContextTokens, in.PriorModel, in.PriorPinned)
		if plan.Verdict == dshSessionStartResumed {
			return plan
		}
		// The thread's session cannot carry this turn. A warm fork of the
		// issue-level parent still beats a cold start, and the warmth guard
		// rejects the same dead session when it is the newest one.
		// Only a fork that actually happens replaces the thread's verdict. A
		// rejected parent leaves the plan as it is: its NewThread mark would
		// hide that this existing thread lost its continuity.
		if fork, ok := decideWarmFork(in); ok && fork.Verdict == sessionStartForkedWarm {
			fork.Reason = plan.Reason + "; " + fork.Reason
			return fork
		}
		return plan
	}
	if fork, ok := decideWarmFork(in); ok {
		return fork
	}
	reason := "new thread: no warm parent to fork"
	if in.Cfg.Policy == sessionGateAlwaysNew {
		reason = "new thread: policy always_new"
	}
	return dshSessionStartPlan{Verdict: dshSessionStartFresh, Reason: reason}
}

// decideWarmFork considers forking the warm issue-level parent for a new
// thread. The second result reports whether this lane produced a verdict at
// all: a policy that does not fork leaves the caller with its own fresh
// verdict instead of a fork decision the operator never asked for.
//
// Warm-only invariant: every gate below must pass before the fork is used.
// A cold, oversized, model-switched or unreachable parent starts fresh, so a
// fork never pays a full cache write to copy stale history.
func decideWarmFork(in sessionStartInput) (dshSessionStartPlan, bool) {
	if in.Cfg.Policy != sessionGateForkOnNewThread {
		return dshSessionStartPlan{}, false
	}
	if !in.Cfg.ForkWhenWarm {
		return dshSessionStartPlan{}, false
	}
	parentID := strings.TrimSpace(in.ForkParentSessionID)
	if parentID == "" {
		return dshSessionStartPlan{}, false
	}
	candidate := dshSessionCandidate{
		SessionID: parentID,
		EndedAt:   parseDshSessionEndedAt(in.ForkParentEndedAt),
		WorkDir:   in.ForkParentWorkDir,
	}
	if !in.ForkSupported {
		return dshSessionStartPlan{Verdict: sessionStartFreshForkUnsupported, Candidate: candidate,
			Reason: "fresh (fork unsupported): " + in.Provider + " has no native session fork", NewThread: true}, true
	}
	if candidate.EndedAt.IsZero() {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: "new thread: parent end time unknown", NewThread: true}, true
	}
	// Role tier model-switch guard, the same one the resume table applies:
	// a fork whose parent cache was armed by another model is a full cold
	// write, not a cache read.
	if prior, current := strings.TrimSpace(in.ForkParentModel), strings.TrimSpace(in.Model); prior != "" && current != "" && prior != current {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: fmt.Sprintf("fresh: model switched from %s to %s", prior, current), NewThread: true}, true
	}
	if in.ForkParentContextTokens > 0 && in.Cfg.ContextCeiling > 0 && in.ForkParentContextTokens >= in.Cfg.ContextCeiling {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: fmt.Sprintf("fresh: context %d at/above ceiling %d", in.ForkParentContextTokens, in.Cfg.ContextCeiling), NewThread: true}, true
	}
	if in.Cfg.ForkMaxIdle <= 0 {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: "new thread: fork window is 0 (fork_max_idle_minutes 0)", NewThread: true}, true
	}
	age := in.Now.Sub(candidate.EndedAt)
	if age < 0 {
		// A clock that disagrees with the server's is not evidence of
		// warmth; treat it as just-ended rather than as a negative age.
		age = 0
	}
	if age > in.Cfg.ForkMaxIdle {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: fmt.Sprintf("cold parent: idle %s > %s", age.Round(time.Second), in.Cfg.ForkMaxIdle), NewThread: true}, true
	}
	if !in.ForkReachable {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: "new thread: parent session store not reachable", NewThread: true}, true
	}
	return dshSessionStartPlan{Verdict: sessionStartForkedWarm, Candidate: candidate,
		ForkParent: candidate.SessionID, Age: age,
		Reason: fmt.Sprintf("forked warm: idle %s <= %s", age.Round(time.Second), in.Cfg.ForkMaxIdle), NewThread: true}, true
}

// decideResumeCandidate runs the S1 warmth/ceiling/model table for one
// candidate. pinned is true only for the parked source a human just
// answered, which bypasses warmth and ceiling on the human's intent.
func decideResumeCandidate(in sessionStartInput, candidate dshSessionCandidate, contextTokens int64, priorModel string, pinned bool) dshSessionStartPlan {
	// A pinned candidate is the conversation a human just answered (S1-A1):
	// the run parked on its question and the answer continues it, so the
	// resume is the human's intent, not an inference from cache warmth. It is
	// judged only on reachability — the table below would call every parked
	// run cold or oversized, because a park has no end time and no telemetry.
	if pinned {
		if in.Reachable != nil && !in.Reachable(candidate) {
			return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
				Reason: "pinned: session store not reachable"}
		}
		return dshSessionStartPlan{Verdict: dshSessionStartResumed, Candidate: candidate,
			ResumeSessionID: candidate.SessionID,
			Reason:          "pinned: answering the run that parked here"}
	}

	if in.Cfg.Policy == sessionGateAlwaysNew {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: "policy always_new"}
	}
	if in.Cfg.Policy == sessionGateAlwaysResume {
		if in.Reachable != nil && !in.Reachable(candidate) {
			return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
				Reason: "policy always_resume: session store not reachable"}
		}
		return dshSessionStartPlan{Verdict: dshSessionStartResumed, Candidate: candidate,
			ResumeSessionID: candidate.SessionID,
			Reason:          "policy always_resume"}
	}

	// Without an end time the cache cannot be judged warm, so nothing is
	// resumed. The candidate stays on the plan so the log line names the
	// skipped session. Antigravity is exempt: its conversations live in the
	// CLI's store, not in a local cache the daemon re-reads, so there is no
	// warmth to judge — and a resume miss fails fast with "conversation not
	// found", which the backend reports as ResumeRejected so the daemon
	// retries fresh within the same task (#12282). Attempting the resume
	// keeps continuity when the conversation is still there; the
	// reachability check below still applies.
	if candidate.EndedAt.IsZero() && in.Provider != "antigravity" {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: dshSessionStartReasonEndUnknown}
	}

	// Role tier model-switch guard: resuming a session on a different model
	// resumes into a cold cache while paying a full-history write. Either
	// side unknown keeps pre-S1 behaviour — only a positive mismatch forces
	// fresh.
	if prior, current := strings.TrimSpace(priorModel), strings.TrimSpace(in.Model); prior != "" && current != "" && prior != current {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: fmt.Sprintf("fresh: model switched from %s to %s", prior, current)}
	}

	// A zero resume window means "never resume unpinned". Without this branch
	// the age comparison below cannot express it: a clock that reads slightly
	// ahead clamps the age to 0, and `0 > 0` is false, so an operator who asked
	// for no resume would still get one.
	if in.Cfg.ResumeMaxIdle <= 0 {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: "cold: resume window is 0 (resume_max_idle_minutes 0)"}
	}

	age := in.Now.Sub(candidate.EndedAt)
	if age < 0 || (candidate.EndedAt.IsZero() && in.Provider == "antigravity") {
		// A clock that disagrees with the server's is not evidence of
		// warmth; treat it as just-ended rather than as a negative age.
		// An unknown end time is the same: only Antigravity reaches this
		// line without one (see above), and unjudgeable is not cold — the
		// reachability check below and ResumeRejected on a miss (#12282)
		// are the guards for that case.
		age = 0
	}
	if age > in.Cfg.ResumeMaxIdle {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: fmt.Sprintf("cold: idle %s > %s", age.Round(time.Second), in.Cfg.ResumeMaxIdle)}
	}

	// Unknown context (zero) skips the ceiling: it reads as "not measured",
	// never as a small session. Only a positively oversized session forces
	// fresh — re-reading 264K+ tokens of history is exactly what the ceiling
	// forbids.
	if contextTokens > 0 && in.Cfg.ContextCeiling > 0 && contextTokens >= in.Cfg.ContextCeiling {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: fmt.Sprintf("fresh: context %d at/above ceiling %d", contextTokens, in.Cfg.ContextCeiling)}
	}

	if in.Reachable != nil && !in.Reachable(candidate) {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: "cold: session store not reachable"}
	}
	return dshSessionStartPlan{Verdict: dshSessionStartResumed, Candidate: candidate,
		ResumeSessionID: candidate.SessionID, Age: age,
		Reason: fmt.Sprintf("warm: idle %s <= %s", age.Round(time.Second), in.Cfg.ResumeMaxIdle)}
}
