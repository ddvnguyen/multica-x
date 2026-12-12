package service

// M-853: runtime-down failover for auto-tier runs.
//
// These pin the two guards the slice changes: a tiered run must not be retried
// on the runtime that just died, and the runtime-down reasons must fail over
// without arming the long reset horizon.

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

func TestTierFailoverEligibleRuntimeDown(t *testing.T) {
	tiered := db.AgentTaskQueue{
		TierID: pgtype.UUID{Bytes: [16]byte{1}, Valid: true},
	}

	for _, reason := range []string{
		taskfailure.ReasonRuntimeOffline.String(),
		taskfailure.ReasonRuntimeRecovery.String(),
		taskfailure.ReasonQueuedExpired.String(),
	} {
		t.Run(reason, func(t *testing.T) {
			if !tierFailoverEligible(tiered, reason, false) {
				t.Fatalf("auto tier run on %s should fail over", reason)
			}
			if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierExplicit = true }), reason, false) {
				t.Fatalf("explicit tier pick on %s must not fail over", reason)
			}
			if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierID = pgtype.UUID{} }), reason, false) {
				t.Fatalf("plain agent on %s must not fail over", reason)
			}
			if tierFailoverEligible(tiered, reason, true) {
				t.Fatalf("auto-retry already made a child for %s; failover would double the work", reason)
			}
		})
	}
}

func TestRetryEligibleSkipsSameRuntimeForTieredRuntimeDown(t *testing.T) {
	mk := func(tierID pgtype.UUID, explicit bool) db.AgentTaskQueue {
		return db.AgentTaskQueue{
			TierID:       tierID,
			TierExplicit: explicit,
			Attempt:      1,
			MaxAttempts:  2,
			IssueID:      pgtype.UUID{Bytes: [16]byte{9}, Valid: true},
		}
	}
	tiered := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}

	// offline/recovery are in retryableReasons; queued_expired never was.
	for _, reason := range []string{
		taskfailure.ReasonRuntimeOffline.String(),
		taskfailure.ReasonRuntimeRecovery.String(),
	} {
		t.Run(reason, func(t *testing.T) {
			if retryEligible(reason, mk(tiered, false)) {
				t.Fatalf("auto tier run on %s must not retry on the same runtime", reason)
			}
			// An explicit pick has no other tier to fall over to; the retry
			// path is still the only recovery, so keep it.
			if !retryEligible(reason, mk(tiered, true)) {
				t.Fatalf("explicit tier pick on %s should keep the retry path", reason)
			}
			// Non-tier agents never fail over, so their retry behaviour is
			// unchanged.
			if !retryEligible(reason, mk(pgtype.UUID{}, false)) {
				t.Fatalf("plain agent on %s should keep the retry path", reason)
			}
		})
	}

	// queued_expired was never retryable: the new gate must not make it so.
	t.Run(taskfailure.ReasonQueuedExpired.String(), func(t *testing.T) {
		for _, task := range []db.AgentTaskQueue{mk(tiered, false), mk(tiered, true), mk(pgtype.UUID{}, false)} {
			if retryEligible(taskfailure.ReasonQueuedExpired.String(), task) {
				t.Fatal("queued_expired must stay out of the same-runtime retry path")
			}
		}
	})
}

func TestRuntimeDownReasonsDoNotArmLongCooldown(t *testing.T) {
	for _, reason := range []string{
		taskfailure.ReasonRuntimeOffline.String(),
		taskfailure.ReasonRuntimeRecovery.String(),
		taskfailure.ReasonQueuedExpired.String(),
	} {
		if tierResettingReasons[reason] {
			t.Fatalf("%s is in tierResettingReasons and would arm the long reset horizon", reason)
		}
		if !tierCooldownReasons[reason] {
			t.Fatalf("%s should cool the failed member for the short default", reason)
		}
	}
}
