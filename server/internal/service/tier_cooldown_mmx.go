package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// Fork-owned tier cooldown helpers extracted from task.go (M-965 seam).
// tierFailureAnchor returns the instant a failed task ended, which is the
// reference a provider-stated reset window must be parsed against. Falling back
// through started_at and created_at covers in-flight rows reported by the
// sweeper; a row that carries no timestamp at all falls back to wall-clock at
// the call site rather than to a zero time.
func tierFailureAnchor(task db.AgentTaskQueue) time.Time {
	for _, ts := range []pgtype.Timestamptz{task.CompletedAt, task.StartedAt, task.CreatedAt} {
		if ts.Valid && !ts.Time.IsZero() {
			return ts.Time
		}
	}
	return time.Time{}
}

// isLocalTierInTx reports whether tierID names a local tier (quota_kinds
// contains "local", M-1079). A missing tier row is not local (arm as today);
// any other lookup error is returned so the caller aborts its transaction
// instead of querying on a poisoned tx (25P02).
func isLocalTierInTx(ctx context.Context, qtx *db.Queries, tierID pgtype.UUID) (bool, error) {
	if !tierID.Valid {
		return false, nil
	}
	tier, err := qtx.GetModelTierByID(ctx, tierID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return tierQuotaKindLocal(tier.QuotaKinds), nil
}

// armTierCooldownInTx cools the failed member (or the tier itself for legacy
// rows with no member) when the failure reason calls for it. Shared by the
// daemon-reported failure path and the sweeper/startup-recovery batch path
// (terminateTasksInTx): a runtime that dies offline must cool its member in
// the same transaction that fails the row, so the failover resolver in
// HandleFailedTasks skips the dead member instead of re-picking it. A reason
// outside tierCooldownReasons is a no-op.
func armTierCooldownInTx(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue, failureReason, errMsg string, zeroOutput bool) error {
	if !tierCooldownReasons[failureReason] && !selectionRefusalCooldown(failureReason, zeroOutput) {
		return nil
	}
	// M-1079: a local tier has no provider quota window to wait out —
	// never arm a cooldown (or strikes, or sibling propagation) on it.
	// Concurrency is gated by provider_slots and runtime health at
	// resolve time; failover exclusion (tier_failover.go) keeps a failed
	// local member out of the chain that replaces it.
	if local, err := isLocalTierInTx(ctx, qtx, task.TierID); err != nil {
		return err
	} else if local {
		return nil
	}
	// M-993: a provider-stated reset is relative to the attempt that hit it.
	// Parsing "resets 9:10am" against wall-clock read time rolls a
	// late-reported failure to the next day, so a live quota wall is re-opened
	// and every later trigger fires into it again. Anchor quota cooldowns to
	// the failed row's own completion time; non-quota reasons keep wall-clock.
	now := time.Now()
	if tierResettingReasons[failureReason] {
		if failedAt := tierFailureAnchor(task); !failedAt.IsZero() {
			now = failedAt
		}
	}
	until := pgtype.Timestamptz{Time: tierCooldownUntil(failureReason, errMsg, now), Valid: true}
	if task.TierMemberID.Valid {
		// M-914: an unparsed quota/rate-limit refusal escalates per consecutive
		// strike instead of the flat 15m default. A refusal that names a
		// precise reset arms that instant and ends the streak.
		if (tierResettingReasons[failureReason] || failureReason == taskfailure.ReasonAgentModelNotFoundOrUnavailable.String()) && failureReason != taskfailure.ReasonPromptPolicyRefused.String() {
			if _, ok := tierResetAt(errMsg, now); !ok {
				strikes, serr := qtx.IncrementModelTierMemberQuotaStrikes(ctx, task.TierMemberID)
				if serr != nil {
					return fmt.Errorf("count quota strike: %w", serr)
				}
				var cooldown time.Duration
				if failureReason == taskfailure.ReasonAgentModelNotFoundOrUnavailable.String() {
					cooldown = tierModelNotFoundStrikeCooldown(strikes)
				} else {
					cooldown = tierQuotaStrikeCooldown(strikes)
				}
				until = pgtype.Timestamptz{Time: now.Add(cooldown), Valid: true}
			} else if err := qtx.ResetModelTierMemberQuotaStrikes(ctx, task.TierMemberID); err != nil {
				return fmt.Errorf("reset quota strikes: %w", err)
			}
		}
		if err := qtx.SetModelTierMemberCooldown(ctx, db.SetModelTierMemberCooldownParams{
			ID:            task.TierMemberID,
			CooldownUntil: until,
		}); err != nil {
			return fmt.Errorf("arm member cooldown: %w", err)
		}
		// M-914: quotas are per upstream key, not per tier row — cool the
		// sibling members sharing this member's (runtime_id, model) to the
		// same deadline so the next resolve cannot re-hit the same quota.
		if err := propagateTierMemberCooldown(ctx, qtx, task.TierMemberID, until); err != nil {
			return err
		}
	} else if task.TierID.Valid {
		if err := qtx.SetModelTierCooldown(ctx, db.SetModelTierCooldownParams{
			ID:            task.TierID,
			CooldownUntil: until,
		}); err != nil {
			return fmt.Errorf("arm tier cooldown: %w", err)
		}
	}
	return nil
}

// propagateTierMemberCooldown cools every enabled member sharing one quota
// pool (runtime_id, model) with the named member to the same deadline. A
// legacy tier row with no member has no pool key and keeps its own cooldown.
// Best-effort on the lookup: the primary member is already cooled above, so
// an unreadable member only loses the sibling propagation, never the arm.
func propagateTierMemberCooldown(ctx context.Context, qtx *db.Queries, memberID pgtype.UUID, until pgtype.Timestamptz) error {
	member, err := qtx.GetModelTierMember(ctx, memberID)
	if err != nil {
		return nil
	}
	if !member.RuntimeID.Valid || member.Model == "" {
		return nil
	}
	if err := qtx.PropagateModelTierMemberCooldown(ctx, db.PropagateModelTierMemberCooldownParams{
		RuntimeID:     member.RuntimeID,
		Model:         member.Model,
		CooldownUntil: until,
	}); err != nil {
		return fmt.Errorf("propagate member cooldown: %w", err)
	}
	return nil
}
