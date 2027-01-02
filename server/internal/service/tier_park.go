package service

// M-838: a bounded park for auto-resolved tier rows.
//
// A tier-resolved task whose selected tiers have no capacity is queued with
// tier_parked and no runtime; the restamp sweep retries it whenever capacity
// may have changed. That is correct backpressure, but only while capacity is
// plausibly coming back. When every auto tier is cooling for hours (the M-829
// report: a policy refusal armed multi-day windows and the task waited ~12h),
// the row sits in queued until the runtime-expiry sweep fails it as
// queued_expired — long after anyone cared.
//
// This file bounds that wait. After DefaultTierParkTimeout (env
// MULTICA_TIER_PARK_TIMEOUT) an auto row stops waiting for its own tiers:
//
//  1. it restamps onto the first enabled tier flagged allow_fallback that has
//     a claimable member slot — manual_only is allowed here, because the Owner
//     designated that tier as the safety net, or
//  2. with no such tier it fails at once as tier_exhausted, naming the tiers
//     and their cooldown-until times, so the issue says why instead of going
//     quiet for hours.
//
// An explicit @agent#tier pick (or a preset pick) is exempt: it named its tier
// and keeps the waiting-for-capacity behaviour (ReasonTierWaitingCapacity).

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// DefaultTierParkTimeout is how long an auto-resolved tier row may stay
// parked with no capacity before the fallback/fail-fast path fires. Short
// enough that a human sees the failure while the trigger is still relevant,
// long enough to absorb a normal 15-minute provider cooldown's tail and
// ordinary slot churn (the Owner's report was a 12-hour wait).
const DefaultTierParkTimeout = 10 * time.Minute

func (s *TaskService) tierParkTimeout() time.Duration {
	if s.TierParkTimeout > 0 {
		return s.TierParkTimeout
	}
	return DefaultTierParkTimeout
}

// tierParkOverdue reports whether task has waited out the bounded park window
// and is eligible for the fallback/fail-fast path. Explicit picks are never
// eligible, whether they arrived as a tier suffix (tier_explicit) or as a
// preset request in the task context.
func (s *TaskService) tierParkOverdue(task db.AgentTaskQueue) bool {
	if task.TierExplicit || taskPresetPick(task) {
		return false
	}
	if !task.CreatedAt.Valid {
		return false
	}
	// M-958: while the session cache is still live, the task is waiting on
	// its own warm member — not on a generic tier — so neither the fallback
	// move nor the tier_exhausted failure may fire yet.
	if task.IsWarmResume && task.WarmWaitUntil.Valid && time.Now().Before(task.WarmWaitUntil.Time) {
		return false
	}
	return time.Since(task.CreatedAt.Time) >= s.tierParkTimeout()
}

func taskPresetPick(task db.AgentTaskQueue) bool {
	if len(task.Context) == 0 {
		return false
	}
	var request struct {
		PresetID string `json:"requested_preset_id"`
		TierID   string `json:"requested_tier_id"`
	}
	if err := json.Unmarshal(task.Context, &request); err != nil {
		return false
	}
	return request.PresetID != "" && request.TierID != ""
}

// resolveFallbackTierForWorkspace picks the first enabled allow_fallback tier
// in the workspace with a claimable member slot. Unlike the normal resolver it
// ignores role membership and auto_pick/manual_only: the flag exists precisely
// to name tiers the ordinary routing would not choose, and this is the only
// path allowed to use a manual-only tier automatically.
func (s *TaskService) resolveFallbackTierForWorkspace(ctx context.Context, workspaceID pgtype.UUID) (tierResolution, bool) {
	return s.resolveFallbackTierForWorkspaceExcluding(ctx, workspaceID, nil)
}

// resolveFallbackTierForWorkspaceExcluding is resolveFallbackTierForWorkspace
// with excluded tier IDs skipped so park-timeout fallback cannot restamp a
// parked card back onto a tier excluded by the 2-failure circuit breaker.
func (s *TaskService) resolveFallbackTierForWorkspaceExcluding(ctx context.Context, workspaceID pgtype.UUID, excluded map[string]bool) (tierResolution, bool) {
	return s.resolveFallbackTierForWorkspaceWithDifficulty(ctx, workspaceID, excluded, HourQuotaColdStartMinDifficulty)
}

func (s *TaskService) resolveFallbackTierForWorkspaceWithDifficulty(ctx context.Context, workspaceID pgtype.UUID, excluded map[string]bool, difficulty int) (tierResolution, bool) {
	var none tierResolution
	tiers, err := s.Queries.ListFallbackModelTiers(ctx, workspaceID)
	if err != nil || len(tiers) == 0 {
		if err != nil {
			logTierPark("list fallback tiers", err)
		}
		return none, false
	}
	if len(excluded) > 0 {
		filtered := make([]db.ModelTier, 0, len(tiers))
		for _, t := range tiers {
			if excluded[t.ID.String()] {
				continue
			}
			filtered = append(filtered, t)
		}
		tiers = filtered
		if len(tiers) == 0 {
			return none, false
		}
	}
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, tiers)
	// M-1331: avoid cold-starting a paid hour_quota window during park
	// fallback on routine/trivial tasks when another fallback tier exists.
	leases := s.hourQuotaLeaseMap(ctx, tiers, membersByTier)
	leaseOf := func(t db.ModelTier) *LeaseStats { return leases[util.UUIDToString(t.ID)] }
	tiers = filterColdHourQuotaForDifficulty(tiers, leaseOf, difficulty)
	now := time.Now()
	av, ok := firstTierMemberWithCapacity(ctx, s.FeatureFlags, s.Queries, tiers, membersByTier, runtimes, now)
	if !ok {
		return none, false
	}
	// qualityFallback=true: this is not the resolver's preferred route, and
	// the run badge should say the tier was chosen as a fallback.
	return tierResolutionForMember(av, true, !av.tier.Quality.Valid), true
}

// parkOverrun is the single entry point the restamp paths call after their
// normal resolution found no capacity. It returns the restamped row when a
// fallback tier took the task; otherwise it fails the row as tier_exhausted
// and returns false. A row that is not overdue (or is an explicit pick) is
// left untouched.
func (s *TaskService) parkOverrun(ctx context.Context, task db.AgentTaskQueue, agent db.Agent) (db.AgentTaskQueue, bool) {
	if !s.tierParkOverdue(task) {
		return task, false
	}
	var excluded map[string]bool
	if task.IssueID.Valid && agent.ID.Valid {
		if issue, err := s.Queries.GetIssue(ctx, task.IssueID); err == nil {
			for _, id := range cardExcludedTierIDs(issue, agent.ID) {
				if excluded == nil {
					excluded = make(map[string]bool)
				}
				excluded[id] = true
			}
		}
	}
	difficulty := HourQuotaColdStartMinDifficulty
	if task.IssueID.Valid {
		important, complex := s.difficultyFromIssue(ctx, agent.WorkspaceID, task.IssueID, nil)
		difficulty = taskDifficulty(important, complex)
	}
	if res, ok := s.resolveFallbackTierForWorkspaceWithDifficulty(ctx, agent.WorkspaceID, excluded, difficulty); ok {
		stamped, err := s.Queries.RestampQueuedTierTask(ctx, db.RestampQueuedTierTaskParams{
			ID:                    task.ID,
			RuntimeID:             res.runtimeID,
			ModelOverride:         res.modelOverride,
			ThinkingLevelOverride: res.thinkingLevel,
			ServiceTierOverride:   res.serviceTier,
			TierID:                res.tierID,
			TierMemberID:          res.memberID,
			TierQualityFallback:   res.qualityFallback,
			TierQualityUnverified: res.qualityUnverified,
			IsWarmResume:          res.isWarmResume,
			WarmWaitUntil:         res.warmWaitUntil,
		})
		if err != nil {
			logTierPark("fallback restamp", err)
			return task, false
		}
		s.captureTierParkFailover(ctx, stamped)
		return stamped, true
	}
	s.failParkedTierTask(ctx, task, agent)
	return task, false
}

// failParkedTierTask fails an overdue parked row with tier_exhausted and the
// human-readable capacity report. HandleFailedTasks then does the normal
// failed-task work — one issue system comment carrying the error text, the
// agent reconcile and the stuck-issue reset. tier_exhausted is deliberately
// absent from retryableReasons, so this never spawns a retry that would park
// into the same exhausted capacity set.
func (s *TaskService) failParkedTierTask(ctx context.Context, task db.AgentTaskQueue, agent db.Agent) {
	message := s.tierParkExhaustedMessage(ctx, agent.WorkspaceID, task)
	failed, err := s.Queries.FailParkedTierTask(ctx, db.FailParkedTierTaskParams{
		ID:            task.ID,
		Error:         message,
		FailureReason: taskfailure.ReasonTierExhausted.String(),
	})
	if err != nil {
		logTierPark("fail parked task", err)
		return
	}
	s.captureTierExhausted(ctx, failed)
	s.HandleFailedTasks(ctx, []db.AgentTaskQueue{failed})
}

// tierParkExhaustedMessage names the workspace tiers and their cooldowns so the
// issue comment explains the failure without a log dive. Bounded to a handful
// of tiers so a large workspace cannot produce an unreadable comment.
func (s *TaskService) tierParkExhaustedMessage(ctx context.Context, workspaceID pgtype.UUID, task db.AgentTaskQueue) string {
	waited := s.tierParkTimeout()
	if task.CreatedAt.Valid {
		waited = time.Since(task.CreatedAt.Time).Round(time.Minute)
	}
	head := fmt.Sprintf(
		"No tier could take this task within %s, so it failed instead of waiting. No tier with allow_fallback had a free slot either.",
		waited,
	)
	details := s.tierCapacityDetails(ctx, workspaceID)
	if details == "" {
		return head
	}
	return head + " " + details + " Free capacity on a tier (or set allow_fallback on one) and retry."
}

// tierCapacityDetails renders up to five tier names with the reason each one is
// unavailable. Anything beyond five is summarized by count.
func (s *TaskService) tierCapacityDetails(ctx context.Context, workspaceID pgtype.UUID) string {
	tiers, err := s.Queries.ListModelTiers(ctx, workspaceID)
	if err != nil || len(tiers) == 0 {
		return ""
	}
	now := time.Now()
	const maxNamed = 5
	parts := make([]string, 0, maxNamed)
	for i, tier := range tiers {
		if i >= maxNamed {
			parts = append(parts, fmt.Sprintf("and %d more tier(s)", len(tiers)-maxNamed))
			break
		}
		details := s.tierUnavailableReason(ctx, tier, now)
		parts = append(parts, fmt.Sprintf("%s (%s)", tier.Name, details))
	}
	return "Tiers: " + strings.Join(parts, "; ") + "."
}

// tierUnavailableReason summarizes why one tier has no claimable slot: its
// earliest member cooldown, a missing runtime, or a full/offline runtime.
func (s *TaskService) tierUnavailableReason(ctx context.Context, tier db.ModelTier, now time.Time) string {
	members, err := s.Queries.ListEnabledModelTierMembersByTier(ctx, tier.ID)
	if err == nil {
		s.overlayMachineCooldownForTierMMX(ctx, &tier, members)
	}
	if err != nil || len(members) == 0 {
		if tierCoolingDown(tier.CooldownUntil, now) {
			return "cooling until " + formatTierDeadline(tier.CooldownUntil.Time)
		}
		return "runtimes offline or slots full"
	}
	var earliest time.Time
	var earliestRaw pgtype.Timestamptz
	for _, member := range members {
		if !tierCoolingDown(member.CooldownUntil, now) {
			continue
		}
		if earliest.IsZero() || member.CooldownUntil.Time.Before(earliest) {
			earliest = member.CooldownUntil.Time
			earliestRaw = member.CooldownUntil
		}
	}
	if !earliest.IsZero() {
		return "cooling until " + formatTierDeadline(earliestRaw.Time)
	}
	return "runtimes offline or slots full"
}

func formatTierDeadline(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04 UTC")
}

func (s *TaskService) captureTierParkFailover(ctx context.Context, task db.AgentTaskQueue) {
	if s.Metrics == nil {
		return
	}
	source, runtimeMode, _ := s.taskMetricsContext(ctx, task)
	s.Metrics.RecordTierParkFailover(source, runtimeMode)
}

func (s *TaskService) captureTierExhausted(ctx context.Context, task db.AgentTaskQueue) {
	if s.Metrics == nil {
		return
	}
	source, runtimeMode, _ := s.taskMetricsContext(ctx, task)
	s.Metrics.RecordTierExhausted(source, runtimeMode)
}

func logTierPark(stage string, err error) {
	slog.Warn("tier park: "+stage, "error", err)
}
