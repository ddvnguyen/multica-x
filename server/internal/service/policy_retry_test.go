package service

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// M-918: the Owner asked for up to three attempts on a Freebuff usage-policy
// refusal before the failure is terminal. The reason is retryable, capped at
// three total attempts, starts each attempt on a fresh thread (it is
// resume-unsafe), and is retried immediately — the provider did not ask us to
// wait, and the tier is only cooled once the last attempt has failed.
func TestPromptPolicyRefusedRetryPolicy(t *testing.T) {
	reason := string(taskfailure.ReasonPromptPolicyRefused)

	if !retryableReasons[reason] {
		t.Fatalf("retryableReasons[%q] = false, want true", reason)
	}
	if !resumeUnsafeFailureReason(reason) {
		t.Fatalf("resumeUnsafeFailureReason(%q) = false, want a fresh thread per attempt", reason)
	}
	for _, tc := range []struct {
		max  int32
		want int32
	}{
		{2, promptPolicyRefusedMaxAttempts},
		{1, 1}, // max_attempts=1 disables retry and is never overridden
		{5, 5}, // widen-only: a larger configured budget is kept
	} {
		if got := retryAttemptCeiling(reason, tc.max); got != tc.want {
			t.Errorf("ceiling(%q, %d) = %d, want %d", reason, tc.max, got, tc.want)
		}
	}
	if got := retryDelayForAttempt(reason, 1); got != time.Duration(0) {
		t.Errorf("retryDelayForAttempt(%q, 1) = %s, want immediate", reason, got)
	}

	// The last attempt is the ceiling, not one past it: attempt 3 of 3 has no
	// retry left, and that is when the tier cooldown is armed.
	mkTask := func(attempt int32) db.AgentTaskQueue {
		return db.AgentTaskQueue{
			Attempt:     attempt,
			MaxAttempts: 2,
			IssueID:     pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
		}
	}
	if !retryEligible(reason, mkTask(2)) {
		t.Errorf("attempt 2 of %d should retry", promptPolicyRefusedMaxAttempts)
	}
	if retryEligible(reason, mkTask(3)) {
		t.Errorf("attempt 3 of %d must be terminal", promptPolicyRefusedMaxAttempts)
	}
}
