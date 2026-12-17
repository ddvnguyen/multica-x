package taskfailure

import "testing"

func TestIsInfraFailure(t *testing.T) {
	infra := []Reason{
		ReasonQueuedExpired,
		ReasonTierExhausted,
		ReasonRuntimeOffline,
		ReasonRuntimeReconnectTimeout,
		ReasonRuntimeRecovery,
		ReasonIdleWatchdog,
		ReasonPromptPolicyRefused,
		ReasonAgentProviderAuthOrAccess,
		ReasonAgentProviderQuotaLimit,
		ReasonAgentProviderCapacityOrRateLimit,
		ReasonAgentProviderServerError,
		ReasonAgentProviderNetwork,
		ReasonAgentModelNotFoundOrUnavailable,
		ReasonAgentRuntimeVersionUnsupported,
		ReasonAgentRuntimeMissingExecutable,
	}
	for _, reason := range infra {
		if !IsInfraFailure(reason.String()) {
			t.Errorf("IsInfraFailure(%q) = false, want true", reason)
		}
	}

	// Agent-fixable, deliberate, or retryable reasons must keep their normal
	// recovery path; an unclassified reason must never be silently dropped.
	notInfra := []Reason{
		ReasonRuntimeAccessRevoked,
		ReasonTimeout,
		ReasonProcessCleanupUnconfirmed,
		ReasonProcessCleanupBlocked,
		ReasonIterationLimit,
		ReasonAgentBlocked,
		ReasonAPIInvalidRequest,
		ReasonSkillBundleUnavailable,
		ReasonRuntimeCLITimeout,
		ReasonEnvironmentPrepareFailed,
		ReasonLocalDirectoryMissing,
		ReasonInvalidTaskIdentity,
		ReasonRuntimeAccessDenied,
		ReasonAgentProviderContentFilter,
		ReasonAgentProcessFailure,
		ReasonAgentEmptyOrUnparseableOutput,
		ReasonAgentTimeout,
		ReasonAgentContextOverflow,
		ReasonAgentMissingConfig,
		ReasonAgentUnknown,
	}
	for _, reason := range notInfra {
		if IsInfraFailure(reason.String()) {
			t.Errorf("IsInfraFailure(%q) = true, want false", reason)
		}
	}
	for _, reason := range []string{"", "not_a_canonical_reason", "agent_error.custom_provider_thing"} {
		if IsInfraFailure(reason) {
			t.Errorf("IsInfraFailure(%q) = true, want false", reason)
		}
	}
}
