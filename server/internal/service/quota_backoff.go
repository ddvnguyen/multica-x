package service

import (
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// M-989: a run that dies on a provider quota wall (Claude's 5-hour limit,
// billing 402, overload 429) must not immediately re-arm a wake or recovery
// run. The fail path already parses the provider's stated reset into the tier
// member cooldown (tierCooldownUntil / tierResetAt); the dispatch gates below
// reuse the same parser and the persisted failure_reason/error instead of
// adding a parallel quota column.
const (
	// providerQuotaFallbackBackoff is used when a quota failure's text names
	// no usable reset instant. Acceptance requires at least a 60-minute wait
	// so a re-wake cannot immediately hit the same wall.
	providerQuotaFallbackBackoff = 60 * time.Minute
	// providerQuotaDeferMargin keeps a deferred wake just past the reset
	// instant instead of racing the provider's clock at the boundary.
	providerQuotaDeferMargin = 2 * time.Minute
)

// providerQuotaFailureReasons are the persisted failure reasons that mean the
// provider refused the run for quota/rate reasons rather than task work.
var providerQuotaFailureReasons = map[string]bool{
	taskfailure.ReasonAgentProviderQuotaLimit.String():          true,
	taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(): true,
}

// isProviderQuotaFailure reports whether a failed run ended on a provider
// quota/rate wall. The persisted reason is authoritative; older rows may
// carry a coarser reason, so the error text is classified as a fallback.
func isProviderQuotaFailure(reason, errMsg string) bool {
	if providerQuotaFailureReasons[reason] {
		return true
	}
	if strings.TrimSpace(errMsg) == "" {
		return false
	}
	switch taskfailure.Classify(errMsg) {
	case taskfailure.ReasonAgentProviderQuotaLimit, taskfailure.ReasonAgentProviderCapacityOrRateLimit:
		return true
	}
	return false
}

// providerQuotaResumeAt returns the instant after which a quota-failed run may
// be resumed. It reuses tierResetAt (M-695/M-908) for every provider reset
// form, and falls back to providerQuotaFallbackBackoff when the text states no
// usable reset (or the instant already passed: ok is false then).
func providerQuotaResumeAt(reason, errMsg string, now time.Time) (time.Time, bool) {
	if !isProviderQuotaFailure(reason, errMsg) {
		return time.Time{}, false
	}
	if at, ok := tierResetAt(errMsg, now); ok {
		return at, true
	}
	return now.Add(providerQuotaFallbackBackoff), true
}

// providerQuotaBlockedUntil reports whether a quota-failed run is still inside
// its backoff window, returning the instant it may resume.
func providerQuotaBlockedUntil(reason, errMsg string, now time.Time) (time.Time, bool) {
	at, ok := providerQuotaResumeAt(reason, errMsg, now)
	if !ok || !at.After(now) {
		return time.Time{}, false
	}
	return at, true
}
