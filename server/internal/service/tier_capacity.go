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

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TierMemberFreeSlots is the one capacity formula. memberSlots is the member's
// provider_slots (a value below 1 means one, matching the resolver's
// historical floor), memberRunning counts the runs stamped on that member and
// runtimeRunning counts every active run on its runtime. A NULL runtimeCap
// means the host cap is unset and only the member quota applies.
func TierMemberFreeSlots(memberSlots int32, memberRunning, runtimeRunning int64, runtimeCap pgtype.Int4) int64 {
	slots := int64(memberSlots)
	if slots < 1 {
		slots = 1
	}
	free := slots - memberRunning
	if runtimeCap.Valid {
		if capFree := int64(runtimeCap.Int32) - runtimeRunning; capFree < free {
			free = capFree
		}
	}
	return free
}

// MemberFreeSlots reads the two active-run counts for one tier member and
// applies TierMemberFreeSlots. The runtime-wide count is only read when the
// runtime has a cap set, so a cap-less runtime costs one query per member.
func MemberFreeSlots(ctx context.Context, q *db.Queries, member db.ModelTierMember, rt db.AgentRuntime) (int64, error) {
	memberRunning, err := q.CountActiveTasksByTierMember(ctx, member.ID)
	if err != nil {
		return 0, err
	}
	runtimeRunning, err := runtimeRunningCount(ctx, q, rt)
	if err != nil {
		return 0, err
	}
	return TierMemberFreeSlots(member.ProviderSlots, memberRunning, runtimeRunning, rt.MaxConcurrentTasks), nil
}

// LegacyTierFreeSlots is MemberFreeSlots for a pre-M481 tier with no member
// rows: those tasks carry only tier_id, so capacity counts on the tier stamp.
func LegacyTierFreeSlots(ctx context.Context, q *db.Queries, tier db.ModelTier, rt db.AgentRuntime) (int64, error) {
	running, err := q.CountActiveTasksByLegacyTier(ctx, tier.ID)
	if err != nil {
		return 0, err
	}
	runtimeRunning, err := runtimeRunningCount(ctx, q, rt)
	if err != nil {
		return 0, err
	}
	return TierMemberFreeSlots(tier.ProviderSlots, running, runtimeRunning, rt.MaxConcurrentTasks), nil
}

// runtimeRunningCount reads the host-wide active count only when the runtime
// cap is set. A nil error with 0 means "no host cap", which the formula treats
// as unbounded.
func runtimeRunningCount(ctx context.Context, q *db.Queries, rt db.AgentRuntime) (int64, error) {
	if !rt.MaxConcurrentTasks.Valid {
		return 0, nil
	}
	return q.CountActiveTasksByRuntime(ctx, rt.ID)
}
