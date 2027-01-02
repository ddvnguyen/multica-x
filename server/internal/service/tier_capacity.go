package service

// M-887: tier capacity is two independent caps, and the provider quota belongs
// to the member, not to the host runtime.
//
// Before this, both the resolver and the role-route probe compared a member's
// provider_slots with CountActiveTasksByRuntime. That conflated two different
// resources:
//
//   - provider_slots is the quota of one (provider, model) route. Every tier
//     member carries its own, but the count was host-wide, so two hung
//     opencode-go runs on one runtime dropped every zen tier on that same
//     runtime to zero free slots even though none of them had a run.
//   - agent_runtime.max_concurrent_tasks is the host cap, genuinely shared by
//     every agent and tier on that runtime, but the resolver never read it: a
//     tier could pick a member whose runtime was already at its cap and the
//     task would then queue on that runtime instead of failing over.
//
// The formula below keeps both: a member's free slots are the smaller of what
// remains under its own quota and what remains under the runtime cap. One
// implementation is shared by the resolver and the probe so the two cannot
// drift apart.

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// warmBurstActive mirrors the claim fence: a warm row keeps its extra slots
// only while its cache window is still open (or has no bounded wait because
// it already had a free slot when stamped).
func warmBurstActive(task db.AgentTaskQueue, now time.Time) bool {
	return task.IsWarmResume && (!task.WarmWaitUntil.Valid || now.Before(task.WarmWaitUntil.Time))
}

// hourQuotaRuntimeCap tightens the effective runtime-wide cap to 1 for a
// single-slot hour_quota tier/member even when agent_runtime.max_concurrent_tasks
// is NULL or > 1, so concurrent runs across different agents and tiers sharing
// one runtime (e.g. Freebuff 0ca44a4e) cannot collide (M-1331).
func hourQuotaRuntimeCap(costModel string, providerSlots int32, rtCap pgtype.Int4) pgtype.Int4 {
	if !isSingleSlotHourQuota(costModel, providerSlots) {
		return rtCap
	}
	if rtCap.Valid && rtCap.Int32 < 1 {
		return rtCap
	}
	return pgtype.Int4{Int32: 1, Valid: true}
}

// hourQuotaAdjustedRuntime returns a shallow copy of rt with MaxConcurrentTasks
// tightened by hourQuotaRuntimeCap. Passing it to MemberFreeSlots /
// LegacyTierFreeSlots ensures committedRuntimeCount reads live occupancy across
// ALL agents and tiers bound to rt.ID.
func hourQuotaAdjustedRuntime(costModel string, providerSlots int32, rt db.AgentRuntime) db.AgentRuntime {
	rt.MaxConcurrentTasks = hourQuotaRuntimeCap(costModel, providerSlots, rt.MaxConcurrentTasks)
	return rt
}

// TierMemberFreeSlots is the one capacity formula. memberSlots is the member's
// provider_slots (a value below 1 means one, matching the resolver's
// historical floor), memberRunning counts the runs stamped on that member and
// runtimeRunning counts every active run on its runtime. A NULL runtimeCap
// means the host cap is unset and only the member quota applies.
func TierMemberFreeSlots(memberSlots, resumeConcurrency int32, memberRunning, runtimeRunning int64, runtimeCap pgtype.Int4) int64 {
	slots := int64(memberSlots)
	if slots < 1 {
		slots = 1
	}
	// M-958: add resume_concurrency burst slots for warm-session reuse.
	slots += int64(resumeConcurrency)
	free := slots - memberRunning
	if runtimeCap.Valid {
		if capFree := int64(runtimeCap.Int32) - runtimeRunning; capFree < free {
			free = capFree
		}
	}
	return free
}

// MemberFreeSlots reads the committed-run counts for one tier member and
// applies TierMemberFreeSlots. The runtime-wide count is only read when the
// runtime has a cap set, so a cap-less runtime costs two queries per member.
// M-897: committed means active runs PLUS queued non-parked rows already
// stamped on the member. Active-only counts let a wakeup burst stamp every
// task onto the same tier because each enqueue saw 0 active; counting the
// stamped backlog makes burst enqueues spill to the next free tier (or park
// when all tiers are reserved). Claim-time checks stay active-only so a
// queued row never blocks its own claim.
func MemberFreeSlots(ctx context.Context, flags *featureflag.Service, q *db.Queries, member db.ModelTierMember, rt db.AgentRuntime) (int64, error) {
	return MemberFreeSlotsForKind(ctx, flags, q, member, rt, false)
}

// MemberFreeSlotsForKind is MemberFreeSlots with the M-958 warm-resume flag.
// A fresh task may use only provider_slots; a task resuming a still-warm
// session may additionally use the member's resume_concurrency burst, while
// the runtime host cap stays the hard ceiling for both. The claim-time SQL
// fence applies the same distinction (TierMemberTaskOverCapacity).
func MemberFreeSlotsForKind(ctx context.Context, flags *featureflag.Service, q *db.Queries, member db.ModelTierMember, rt db.AgentRuntime, isWarmResume bool) (int64, error) {
	memberCommitted, err := committedMemberCount(ctx, q, member.ID)
	if err != nil {
		return 0, err
	}
	runtimeCommitted, err := committedRuntimeCount(ctx, q, rt)
	if err != nil {
		return 0, err
	}
	var burst int32
	if isWarmResume {
		burst = member.ResumeConcurrency
	}
	return capFreeByMachineRuntime(ctx, flags, q, rt, pgtype.UUID{}, TierMemberFreeSlots(member.ProviderSlots, burst, memberCommitted, runtimeCommitted, rt.MaxConcurrentTasks))
}

// MemberFreeSlotsForKindExcluding is MemberFreeSlotsForKind with one queued
// row dropped from the committed counts. The stale-stamp sweep evaluates a
// queued row against its own stamp's capacity; without the exclusion the
// row counts against itself and an idle provider_slots=1 member falsely
// reads as full (M-1009). The excluded row is queued by construction, so
// only the queued counts change. An invalid excludeID is exactly
// MemberFreeSlotsForKind.
func MemberFreeSlotsForKindExcluding(ctx context.Context, flags *featureflag.Service, q *db.Queries, member db.ModelTierMember, rt db.AgentRuntime, isWarmResume bool, excludeID pgtype.UUID) (int64, error) {
	if !excludeID.Valid {
		return MemberFreeSlotsForKind(ctx, flags, q, member, rt, isWarmResume)
	}
	memberCommitted, err := committedMemberCountExcluding(ctx, q, member.ID, excludeID)
	if err != nil {
		return 0, err
	}
	runtimeCommitted, err := committedRuntimeCountExcluding(ctx, q, rt, excludeID)
	if err != nil {
		return 0, err
	}
	var burst int32
	if isWarmResume {
		burst = member.ResumeConcurrency
	}
	return capFreeByMachineRuntime(ctx, flags, q, rt, excludeID, TierMemberFreeSlots(member.ProviderSlots, burst, memberCommitted, runtimeCommitted, rt.MaxConcurrentTasks))
}

// LegacyTierFreeSlotsExcluding is LegacyTierFreeSlots with one queued row
// dropped from the committed counts, for the same stale-sweep self-count
// reason as MemberFreeSlotsForKindExcluding. An invalid excludeID is
// exactly LegacyTierFreeSlots.
func LegacyTierFreeSlotsExcluding(ctx context.Context, flags *featureflag.Service, q *db.Queries, tier db.ModelTier, rt db.AgentRuntime, excludeID pgtype.UUID) (int64, error) {
	if !excludeID.Valid {
		return LegacyTierFreeSlots(ctx, flags, q, tier, rt)
	}
	rt = hourQuotaAdjustedRuntime(tier.CostModel, tier.ProviderSlots, rt)
	committed, err := committedLegacyTierCountExcluding(ctx, q, tier.ID, excludeID)
	if err != nil {
		return 0, err
	}
	runtimeCommitted, err := committedRuntimeCountExcluding(ctx, q, rt, excludeID)
	if err != nil {
		return 0, err
	}
	return capFreeByMachineRuntime(ctx, flags, q, rt, excludeID, TierMemberFreeSlots(tier.ProviderSlots, 0, committed, runtimeCommitted, rt.MaxConcurrentTasks))
}

// LegacyTierFreeSlots is MemberFreeSlots for a pre-M481 tier with no member
// rows: those tasks carry only tier_id, so capacity counts on the tier stamp.
func LegacyTierFreeSlots(ctx context.Context, flags *featureflag.Service, q *db.Queries, tier db.ModelTier, rt db.AgentRuntime) (int64, error) {
	rt = hourQuotaAdjustedRuntime(tier.CostModel, tier.ProviderSlots, rt)
	committed, err := committedLegacyTierCount(ctx, q, tier.ID)
	if err != nil {
		return 0, err
	}
	runtimeCommitted, err := committedRuntimeCount(ctx, q, rt)
	if err != nil {
		return 0, err
	}
	return capFreeByMachineRuntime(ctx, flags, q, rt, pgtype.UUID{}, TierMemberFreeSlots(tier.ProviderSlots, 0, committed, runtimeCommitted, rt.MaxConcurrentTasks))
}

// committedMemberCount is active runs plus queued non-parked rows stamped on
// one tier member. Parked rows are excluded: they hold no stamp to defend and
// the runtimeless sweep re-resolves them separately.
func committedMemberCount(ctx context.Context, q *db.Queries, memberID pgtype.UUID) (int64, error) {
	active, err := q.CountActiveTasksByTierMember(ctx, memberID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByTierMember(ctx, memberID)
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// committedLegacyTierCount is committedMemberCount for a pre-M481 tier stamp.
func committedLegacyTierCount(ctx context.Context, q *db.Queries, tierID pgtype.UUID) (int64, error) {
	active, err := q.CountActiveTasksByLegacyTier(ctx, tierID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByLegacyTier(ctx, tierID)
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// committedRuntimeCount is the host-wide committed count, read only when the
// runtime cap is set. A nil error with 0 means "no host cap", which the
// formula treats as unbounded.
func committedRuntimeCount(ctx context.Context, q *db.Queries, rt db.AgentRuntime) (int64, error) {
	if !rt.MaxConcurrentTasks.Valid {
		return 0, nil
	}
	active, err := q.CountActiveTasksByRuntime(ctx, rt.ID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByRuntime(ctx, rt.ID)
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// committedMemberCountExcluding is committedMemberCount with one queued row
// dropped from the queued count. The excluded row is queued, so the active
// count is read unchanged.
func committedMemberCountExcluding(ctx context.Context, q *db.Queries, memberID, excludeID pgtype.UUID) (int64, error) {
	active, err := q.CountActiveTasksByTierMember(ctx, memberID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByTierMemberExcluding(ctx, db.CountQueuedTasksByTierMemberExcludingParams{
		TierMemberID: memberID,
		ExcludeID:    excludeID,
	})
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// committedLegacyTierCountExcluding is committedLegacyTierCount with one
// queued row dropped from the queued count.
func committedLegacyTierCountExcluding(ctx context.Context, q *db.Queries, tierID, excludeID pgtype.UUID) (int64, error) {
	active, err := q.CountActiveTasksByLegacyTier(ctx, tierID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByLegacyTierExcluding(ctx, db.CountQueuedTasksByLegacyTierExcludingParams{
		TierID:    tierID,
		ExcludeID: excludeID,
	})
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// committedRuntimeCountExcluding is committedRuntimeCount with one queued
// row dropped from the queued count.
func committedRuntimeCountExcluding(ctx context.Context, q *db.Queries, rt db.AgentRuntime, excludeID pgtype.UUID) (int64, error) {
	if !rt.MaxConcurrentTasks.Valid {
		return 0, nil
	}
	active, err := q.CountActiveTasksByRuntime(ctx, rt.ID)
	if err != nil {
		return 0, err
	}
	queued, err := q.CountQueuedTasksByRuntimeExcluding(ctx, db.CountQueuedTasksByRuntimeExcludingParams{
		RuntimeID: rt.ID,
		ExcludeID: excludeID,
	})
	if err != nil {
		return 0, err
	}
	return active + queued, nil
}

// capFreeByMachineRuntime applies the owner + daemon + runtime_key machine cap
// (machine_runtime_limit) to a free-slot count from TierMemberFreeSlots. The
// runtime's max_concurrent_tasks only counts rows on that one agent_runtime,
// but the machine cap is shared by every workspace and every agent (tiered or
// not) on the same daemon and provider/profile key. Without it the resolver
// reported free slots on a machine that claim-time enforcement then refused,
// and the task queued behind the cap (M-1190). excludeID drops one queued row
// for the stale-stamp sweep (M-1009). A runtime with no configured machine
// limit is unbounded here.
func capFreeByMachineRuntime(ctx context.Context, flags *featureflag.Service, q *db.Queries, rt db.AgentRuntime, excludeID pgtype.UUID, free int64) (int64, error) {
	if free <= 0 {
		return free, nil
	}
	// The machine cap follows the shared MMX config flag (default on). When the
	// flag is off, resolver routing falls back to the runtime-only formula.
	if !featureflags.MmxSharedConfigEnabled(ctx, flags) {
		return free, nil
	}
	machineFree, bounded, err := machineRuntimeFreeSlots(ctx, q, rt, excludeID)
	if err != nil {
		return 0, err
	}
	if bounded && machineFree < free {
		return machineFree, nil
	}
	return free, nil
}

// machineRuntimeFreeSlots returns the slots left under the machine cap that
// covers rt, counting active and queued (non-parked) rows of every workspace
// and every agent on the same owner + daemon + runtime_key. bounded is false
// when rt has no owner/daemon identity or no machine_runtime_limit row.
// The claim-time check (checkMachineRuntimeLimitMMX) stays active-only; this
// read is advisory for routing and must not block a queued row's own claim.
func machineRuntimeFreeSlots(ctx context.Context, q *db.Queries, rt db.AgentRuntime, excludeID pgtype.UUID) (int64, bool, error) {
	if q == nil || !rt.ID.Valid {
		return 0, false, nil
	}
	target, err := q.GetMMXMachineRuntimeTarget(ctx, rt.ID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	if !target.OwnerID.Valid || !target.DaemonID.Valid || target.RuntimeKey == "" {
		return 0, false, nil
	}
	limit, err := q.GetMMXMachineRuntimeLimit(ctx, db.GetMMXMachineRuntimeLimitParams{
		OwnerID:    util.UUIDToString(target.OwnerID),
		DaemonID:   target.DaemonID.String,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	active, err := q.CountMMXActiveTasksByMachineRuntime(ctx, db.CountMMXActiveTasksByMachineRuntimeParams{
		OwnerID:    target.OwnerID,
		DaemonID:   target.DaemonID,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		return 0, false, err
	}
	queued, err := q.CountMMXQueuedTasksByMachineRuntime(ctx, db.CountMMXQueuedTasksByMachineRuntimeParams{
		ExcludeID:  excludeID,
		OwnerID:    target.OwnerID,
		DaemonID:   target.DaemonID,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		return 0, false, err
	}
	return int64(limit) - active - queued, true, nil
}
