package service

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func idleWatchdogTestIssue(t *testing.T, md map[string]any) db.Issue {
	t.Helper()
	var raw []byte
	if md != nil {
		var err error
		raw, err = json.Marshal(md)
		if err != nil {
			t.Fatalf("marshal metadata: %v", err)
		}
	}
	return db.Issue{
		ID:          pgtype.UUID{Bytes: [16]byte{1, 2, 3, 4}, Valid: true},
		WorkspaceID: pgtype.UUID{Bytes: [16]byte{5, 6, 7, 8}, Valid: true},
		Metadata:    raw,
	}
}

func TestCardIdleWatchdogDecision_BackoffAndCap(t *testing.T) {
	now := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
	agentA := pgtype.UUID{Bytes: [16]byte{0xaa}, Valid: true}
	agentB := pgtype.UUID{Bytes: [16]byte{0xbb}, Valid: true}

	t.Run("no history allows immediate enqueue", func(t *testing.T) {
		issue := idleWatchdogTestIssue(t, nil)
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.IsZero() || strikes != 0 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want zero/false/0", deferTo, block, strikes)
		}
	})

	t.Run("strike 1 active defers instead of immediate retry", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.Equal(until) || strikes != 1 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want %v/false/1", deferTo, block, strikes, until)
		}
		// Other agent on the same card is unaffected.
		otherDefer, otherBlock, otherStrikes := cardIdleWatchdogDecision(issue, agentB, now)
		if otherBlock || !otherDefer.IsZero() || otherStrikes != 0 {
			t.Fatalf("other agent affected: deferTo=%v block=%v strikes=%d", otherDefer, otherBlock, otherStrikes)
		}
	})

	t.Run("strike 2 active blocks automatic re-enqueue", func(t *testing.T) {
		until := now.Add(time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if !block || !deferTo.Equal(until) || strikes != 2 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want %v/true/2", deferTo, block, strikes, until)
		}
	})

	t.Run("expired backoff releases retry while keeping strike count", func(t *testing.T) {
		past := now.Add(-time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): past.Format(time.RFC3339),
		})
		deferTo, block, strikes := cardIdleWatchdogDecision(issue, agentA, now)
		if block || !deferTo.IsZero() || strikes != 2 {
			t.Fatalf("got deferTo=%v block=%v strikes=%d, want zero/false/2", deferTo, block, strikes)
		}
	})
}

func TestApplyCardIdleWatchdogBackoffMMX(t *testing.T) {
	now := time.Date(2027, 1, 2, 5, 0, 0, 0, time.UTC)
	agentA := pgtype.UUID{Bytes: [16]byte{0xcc}, Valid: true}

	t.Run("strike 1 sets fireAt when unset", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !fireAt.Valid || !fireAt.Time.Equal(until) {
			t.Fatalf("fireAt = %v (valid=%v), want %v", fireAt.Time, fireAt.Valid, until)
		}
	})

	t.Run("strike 1 keeps an even later fireAt", func(t *testing.T) {
		until := now.Add(30 * time.Minute)
		later := now.Add(2 * time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "1",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		fireAt := pgtype.Timestamptz{Time: later, Valid: true}
		if err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !fireAt.Valid || !fireAt.Time.Equal(later) {
			t.Fatalf("fireAt = %v, want preserved %v", fireAt.Time, later)
		}
	})

	t.Run("strike 2 returns ErrIdleWatchdogCircuitBreaker", func(t *testing.T) {
		until := now.Add(time.Hour)
		issue := idleWatchdogTestIssue(t, map[string]any{
			cardIdleWatchdogStrikesKey(agentA):    "2",
			cardIdleWatchdogRetryAfterKey(agentA): until.Format(time.RFC3339),
		})
		var fireAt pgtype.Timestamptz
		err := applyCardIdleWatchdogBackoffMMX(issue, agentA, &fireAt, now)
		if !errors.Is(err, ErrIdleWatchdogCircuitBreaker) {
			t.Fatalf("err = %v, want ErrIdleWatchdogCircuitBreaker", err)
		}
		if fireAt.Valid {
			t.Fatalf("fireAt should stay unset when blocked, got %v", fireAt.Time)
		}
	})

	t.Run("two-strike threshold stops immediate 6x retry storm", func(t *testing.T) {
		// Simulate consecutive zero-output stops at 2m45s cadence:
		// 1st stop arms 30m backoff; 2nd stop arms 1h backoff and trips the cap.
		saved := tierIdleWatchdogCooldownBase
		tierIdleWatchdogCooldownBase = DefaultTierIdleWatchdogCooldown
		t.Cleanup(func() { tierIdleWatchdogCooldownBase = saved })

		firstBackoff := tierIdleWatchdogCooldown(1)
		secondBackoff := tierIdleWatchdogCooldown(2)
		if firstBackoff < 30*time.Minute {
			t.Fatalf("strike 1 backoff = %s, want >= 30m", firstBackoff)
		}
		if secondBackoff != 2*firstBackoff {
			t.Fatalf("strike 2 backoff = %s, want 2x strike 1 (%s)", secondBackoff, 2*firstBackoff)
		}
		if cardIdleWatchdogThreshold != 2 {
			t.Fatalf("cardIdleWatchdogThreshold = %d, want 2", cardIdleWatchdogThreshold)
		}
	})
}
