package taskfailure

import "slices"

// ReasonLeaseExpiredNoExtension: a run's soft time lease was up, it was told,
// and it did not run `multica task extend` within the grace window (M-1192).
// Not retryable: a retry would only repeat the same stalled execution.
const ReasonLeaseExpiredNoExtension Reason = "lease_expired_no_extension"

// Listed with the other platform reasons, ahead of the agent-process ones.
// Registered from here so upstream's failure.go stays untouched.
func init() {
	at := slices.Index(allReasons, ReasonRuntimeAccessDenied) + 1
	allReasons = slices.Insert(allReasons, at, ReasonLeaseExpiredNoExtension)
}
