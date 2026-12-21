package service

// M-853: runtime-down failover for auto-tier runs.
//
// These pin the two guards the slice changes: a tiered run must not be retried
// on the runtime that just died, and the runtime-down reasons must fail over
// without arming the long reset horizon.

import (
	"encoding/json"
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
			if !tierFailoverEligible(tiered, reason, false, false, false) {
				t.Fatalf("auto tier run on %s should fail over", reason)
			}
			if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierExplicit = true }), reason, false, false, false) {
				t.Fatalf("explicit tier pick on %s must not fail over", reason)
			}
			if tierFailoverEligible(withTier(tiered, func(q *db.AgentTaskQueue) { q.TierID = pgtype.UUID{} }), reason, false, false, false) {
				t.Fatalf("plain agent on %s must not fail over", reason)
			}
			if tierFailoverEligible(tiered, reason, true, false, false) {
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

	// A tiered chat turn has no issue for a failover replacement to attach
	// to, and a tiered task with no issue at all cannot fail over either:
	// both keep the same-runtime retry path.
	t.Run("tiered chat keeps retry on runtime down", func(t *testing.T) {
		chat := mk(tiered, false)
		chat.IssueID = pgtype.UUID{}
		chat.ChatSessionID = pgtype.UUID{Bytes: [16]byte{7}, Valid: true}
		for _, reason := range []string{
			taskfailure.ReasonRuntimeOffline.String(),
			taskfailure.ReasonRuntimeRecovery.String(),
		} {
			if !retryEligible(reason, chat) {
				t.Fatalf("tiered chat turn on %s should keep the retry path", reason)
			}
		}
	})
	t.Run("tiered quick-create keeps retry on runtime down", func(t *testing.T) {
		// A tiered quick-create run has no issue for a failover replacement
		// to attach to, so it keeps the same-runtime retry path.
		qc, err := json.Marshal(map[string]string{
			"type":              "quick_create",
			"source_context_id": "qc-src-1",
		})
		if err != nil {
			t.Fatalf("marshal quick-create context: %v", err)
		}
		issueless := mk(tiered, false)
		issueless.IssueID = pgtype.UUID{}
		issueless.Context = qc
		for _, reason := range []string{
			taskfailure.ReasonRuntimeOffline.String(),
			taskfailure.ReasonRuntimeRecovery.String(),
		} {
			if !retryEligible(reason, issueless) {
				t.Fatalf("tiered quick-create run on %s should keep the retry path", reason)
			}
		}
	})
}

// TestRuntimeDownReasonsArmNoCooldown pins the M-1079 correction
// (superseding M-853's short cooldown): a runtime-down failure is not a
// quota window, so it arms no cooldown at all. Runtime health is gated
// live at resolve time and failover exclusion keeps the failed member
// out of its chain; tierRuntimeDownReasons still drives failover
// eligibility and same-runtime retry suppression.
func TestRuntimeDownReasonsArmNoCooldown(t *testing.T) {
	for _, reason := range []string{
		taskfailure.ReasonRuntimeOffline.String(),
		taskfailure.ReasonRuntimeRecovery.String(),
		taskfailure.ReasonQueuedExpired.String(),
	} {
		if tierResettingReasons[reason] {
			t.Fatalf("%s is in tierResettingReasons and would arm the long reset horizon", reason)
		}
		if tierCooldownReasons[reason] {
			t.Fatalf("%s must not arm a cooldown: runtime health is not quota (M-1079)", reason)
		}
		if !tierRuntimeDownReasons[reason] {
			t.Fatalf("%s should stay in tierRuntimeDownReasons for failover/retry policy", reason)
		}
	}
}
