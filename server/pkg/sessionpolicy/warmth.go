package sessionpolicy

import (
	"fmt"
	"strings"
	"time"
)

// CanonicalModelID reduces a model id to its provider-free form: trimmed,
// lowercased, with everything up to the last slash stripped. The daemon
// qualifies a persisted id against the runtime catalog before the session
// gate (and an older stored prior-session model may carry a provider prefix
// the current run's id lacks), so warmth must compare model identity
// provider-free or a mere prefix difference reads as a model switch.
func CanonicalModelID(model string) string {
	model = strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(model, "/"); i >= 0 {
		model = model[i+1:]
	}
	return strings.TrimSpace(model)
}

// WarmthInput is every fact the shared warmth contract reads. Reachability
// of the candidate's session store is deliberately absent: it is a
// caller-side property (the daemon probes its local store; the server
// judges affinity differently), so each caller applies it after a warm
// verdict. EndUnknownResumable marks providers whose sessions live in the
// provider's own store rather than a local cache (antigravity), where an
// unknown end time is unjudgeable rather than cold.
type WarmthInput struct {
	Policy              Policy
	Now, EndedAt        time.Time
	ContextTokens       int64
	PriorModel, Model   string
	Pinned              bool
	EndUnknownResumable bool
}

// WarmthVerdict is the contract's answer. Age and Window are always
// populated (Age clamped at zero, zero when the end time is unknown) so
// callers can log the numbers behind the call without recomputing them.
type WarmthVerdict struct {
	Warm        bool
	Reason      string
	Age, Window time.Duration
}

// EvaluateWarmth is the single warm-session reuse contract shared by the
// daemon's session gate and the server's warm-affinity judgement, so the
// two layers cannot stamp different answers for the same candidate.
// First match wins:
//
//	pinned                               -> warm (human intent)
//	policy always_new                    -> cold
//	policy always_resume                 -> warm
//	end time unknown (not resumable)     -> cold
//	model switched (canonical compare)   -> cold
//	resume window <= 0                   -> cold
//	idle longer than the window          -> cold
//	context at/above the ceiling         -> cold
//	otherwise                            -> warm
//
// Reachability is the caller's to apply after a warm verdict.
func EvaluateWarmth(in WarmthInput) WarmthVerdict {
	window := in.Policy.ResumeMaxIdle()
	var age time.Duration
	if !in.EndedAt.IsZero() {
		age = in.Now.Sub(in.EndedAt)
		if age < 0 {
			// A clock that disagrees with the server's is not evidence
			// of warmth; treat it as just-ended.
			age = 0
		}
	}
	verdict := WarmthVerdict{Age: age, Window: window}

	if in.Pinned {
		verdict.Warm = true
		verdict.Reason = "pinned: answering the run that parked here"
		return verdict
	}

	policyName := ""
	if in.Policy.Policy != nil {
		policyName = *in.Policy.Policy
	}
	switch policyName {
	case PolicyAlwaysNew:
		verdict.Reason = "policy always_new"
		return verdict
	case PolicyAlwaysResume:
		verdict.Warm = true
		verdict.Reason = "policy always_resume"
		return verdict
	}

	if in.EndedAt.IsZero() && !in.EndUnknownResumable {
		verdict.Reason = "no end time: cache warmth unknown"
		return verdict
	}

	if prior, current := CanonicalModelID(in.PriorModel), CanonicalModelID(in.Model); prior != "" && current != "" && prior != current {
		verdict.Reason = fmt.Sprintf("fresh: model switched from %s to %s", strings.TrimSpace(in.PriorModel), strings.TrimSpace(in.Model))
		return verdict
	}

	if window <= 0 {
		verdict.Reason = "cold: resume window is 0 (resume_max_idle_minutes 0)"
		return verdict
	}
	if age > window {
		verdict.Reason = fmt.Sprintf("cold: idle %s > %s", age.Round(time.Second), window)
		return verdict
	}

	if ceiling := in.Policy.ContextCeiling(); in.ContextTokens > 0 && ceiling > 0 && in.ContextTokens >= ceiling {
		verdict.Reason = fmt.Sprintf("fresh: context %d at/above ceiling %d", in.ContextTokens, ceiling)
		return verdict
	}

	verdict.Warm = true
	verdict.Reason = fmt.Sprintf("warm: idle %s <= %s", age.Round(time.Second), window)
	return verdict
}
