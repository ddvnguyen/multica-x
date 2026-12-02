package daemon

// S1 (M-667): the unified, provider-neutral session gate.
//
// dsh_session_start.go gated only dsh runs; every other harness resumed
// whatever GetLastTaskSession returned, unconditionally. This file generalizes
// that gate to all providers with three built-in controls (policy, resume
// window, context ceiling) plus the Role model-switch guard, wired at
// daemon.go's session-start site for every provider.
//
// Decision table (first match wins):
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
import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

//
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
// built-ins, and supplies the policy, the resume window and the context
// ceiling. A claim without the field (an older server) keeps S1's built-ins
// (Owner decision 01a22817-b615): policy resume_within_window, 60m window,
// 264000-token ceiling. MULTICA_SESSION_POLICY stays the local off-switch
// (always_resume restores legacy behaviour, always_new disables resume
// outright) and wins over the server setting when it names a policy.

// sessionGatePolicy names how the unified gate chooses a session.
type sessionGatePolicy string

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
)

// sessionGateConfig is the resolved gate configuration. The server resolves it
// per (runtime, agent) from the typed settings contract and sends it on the
// claim as effective_session_policy; MULTICA_SESSION_POLICY remains the local
// off-switch.
type sessionGateConfig struct {
	Policy         sessionGatePolicy
	ResumeMaxIdle  time.Duration
	ContextCeiling int64
}

// defaultSessionGateConfig returns the S1 built-ins.
func defaultSessionGateConfig() sessionGateConfig {
	return sessionGateConfig{
		Policy:         sessionGateResumeWithinWindow,
		ResumeMaxIdle:  sessionGateDefaultResumeMaxIdle,
		ContextCeiling: sessionGateDefaultContextCeiling,
	}
}

// sessionGateConfigForPolicy turns the server-resolved policy into the gate's
// configuration. A nil policy (an older server that does not send the field)
// keeps the built-ins, which is exactly S1's behaviour.
//
// fork_on_new_thread resumes within the window today: S3 (M-669) adds the fork
// itself, and until then the only safe reading of the policy is the one that
// does not silently change which sessions continue.
func sessionGateConfigForPolicy(p *sessionpolicy.Policy) sessionGateConfig {
	cfg := defaultSessionGateConfig()
	if p == nil {
		return cfg
	}
	cfg.Policy = sessionGatePolicyFor(*p)
	cfg.ResumeMaxIdle = p.ResumeMaxIdle()
	cfg.ContextCeiling = p.ContextCeiling()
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
	PriorSessionID     string
	PriorEndedAt       string
	PriorWorkDir       string
	PriorPinned        bool
	PriorContextTokens int64
	PriorModel         string
	// DshSeed carries the dsh-only inputs for the cold summary seeder hook.
	// Nil for every other provider, which never seeds.
	DshSeed *dshSessionStartInput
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

// decideUnifiedSessionStart runs the S1 gate for every non-dsh provider.
func decideUnifiedSessionStart(in sessionStartInput) dshSessionStartPlan {
	candidate := dshSessionCandidate{
		SessionID: in.PriorSessionID,
		EndedAt:   parseDshSessionEndedAt(in.PriorEndedAt),
		WorkDir:   in.PriorWorkDir,
	}
	if strings.TrimSpace(candidate.SessionID) == "" {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Reason: "no prior session"}
	}

	// A pinned candidate is the conversation a human just answered (S1-A1):
	// the run parked on its question and the answer continues it, so the
	// resume is the human's intent, not an inference from cache warmth. It is
	// judged only on reachability — the table below would call every parked
	// run cold or oversized, because a park has no end time and no telemetry.
	if in.PriorPinned {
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
	// skipped session.
	if candidate.EndedAt.IsZero() {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Reason: dshSessionStartReasonEndUnknown}
	}

	// Role tier model-switch guard: resuming a session on a different model
	// resumes into a cold cache while paying a full-history write. Either
	// side unknown keeps pre-S1 behaviour — only a positive mismatch forces
	// fresh.
	if prior, current := strings.TrimSpace(in.PriorModel), strings.TrimSpace(in.Model); prior != "" && current != "" && prior != current {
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
	if age < 0 {
		// A clock that disagrees with the server's is not evidence of
		// warmth; treat it as just-ended rather than as a negative age.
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
	if in.PriorContextTokens > 0 && in.Cfg.ContextCeiling > 0 && in.PriorContextTokens >= in.Cfg.ContextCeiling {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: fmt.Sprintf("fresh: context %d at/above ceiling %d", in.PriorContextTokens, in.Cfg.ContextCeiling)}
	}

	if in.Reachable != nil && !in.Reachable(candidate) {
		return dshSessionStartPlan{Verdict: dshSessionStartFresh, Candidate: candidate,
			Age: age, Reason: "cold: session store not reachable"}
	}
	return dshSessionStartPlan{Verdict: dshSessionStartResumed, Candidate: candidate,
		ResumeSessionID: candidate.SessionID, Age: age,
		Reason: fmt.Sprintf("warm: idle %s <= %s", age.Round(time.Second), in.Cfg.ResumeMaxIdle)}
}
