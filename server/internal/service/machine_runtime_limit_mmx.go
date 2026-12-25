package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// checkMachineRuntimeLimitMMX enforces the machine-wide concurrency cap shared
// by the same owner's runtime instances across workspaces. It serializes count
// + decision on the machine runtime key so two workspaces cannot both pass the
// last slot in the same instant. A missing target identity (cloud runtime,
// legacy runtime without daemon/owner) or no configured limit is a no-op.
func (s *TaskService) checkMachineRuntimeLimitMMX(ctx context.Context, qtx *db.Queries, runtimeID pgtype.UUID) (blocked bool, running int64, limit int32, err error) {
	if s == nil || qtx == nil || !runtimeID.Valid {
		return false, 0, 0, nil
	}
	if !featureflags.MmxSharedConfigEnabled(ctx, s.FeatureFlags) {
		return false, 0, 0, nil
	}
	target, err := qtx.GetMMXMachineRuntimeTarget(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, 0, nil
		}
		return false, 0, 0, err
	}
	if !target.OwnerID.Valid || !target.DaemonID.Valid || target.RuntimeKey == "" {
		return false, 0, 0, nil
	}
	lockArgs := db.LockMMXMachineRuntimeKeyParams{
		OwnerID:    util.UUIDToString(target.OwnerID),
		DaemonID:   target.DaemonID.String,
		RuntimeKey: target.RuntimeKey,
	}
	if err := qtx.LockMMXMachineRuntimeKey(ctx, lockArgs); err != nil {
		return false, 0, 0, err
	}
	limitRow, err := qtx.GetMMXMachineRuntimeLimit(ctx, db.GetMMXMachineRuntimeLimitParams{
		OwnerID:    lockArgs.OwnerID,
		DaemonID:   lockArgs.DaemonID,
		RuntimeKey: lockArgs.RuntimeKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, 0, 0, nil
		}
		return false, 0, 0, err
	}
	active, err := qtx.CountMMXActiveTasksByMachineRuntime(ctx, db.CountMMXActiveTasksByMachineRuntimeParams{
		OwnerID:    target.OwnerID,
		DaemonID:   target.DaemonID,
		RuntimeKey: target.RuntimeKey,
	})
	if err != nil {
		return false, 0, 0, err
	}
	if active >= int64(limitRow) {
		return true, active, limitRow, nil
	}
	return false, active, limitRow, nil
}

func (s *TaskService) checkMachineRuntimeLimitOnClaimMMX(ctx context.Context, qtx *db.Queries, runtimeID pgtype.UUID, outcome *string, detail *claimDecisionDetail) (bool, error) {
	blocked, running, limit, err := s.checkMachineRuntimeLimitMMX(ctx, qtx, runtimeID)
	if err != nil {
		*outcome = claimOutcomeErrorCountRunning
		return false, fmt.Errorf("check machine runtime limit: %w", err)
	}
	if !blocked {
		return false, nil
	}
	*detail = claimDecisionDetail{running: running, maxConcurrent: int64(limit)}
	*outcome = claimOutcomeRuntimeNoCapacity
	return true, nil
}

// propagateMachineCooldownAfterCommitMMX copies each failure's machine-wide
// cooldown after the fail transaction committed. Propagation is best-effort:
// a cross-workspace write must never abort or roll back the task failure, and
// the resolver's read overlay covers the brief gap before these writes land.
func (s *TaskService) propagateMachineCooldownAfterCommitMMX(ctx context.Context, tasks []db.AgentTaskQueue) {
	for _, task := range tasks {
		if err := s.propagateMachineCooldownFromTaskMMX(ctx, s.Queries, task); err != nil {
			slog.Warn("machine cooldown propagation failed",
				"task_id", util.UUIDToString(task.ID),
				"error", err,
			)
		}
	}
}

// propagateMachineCooldownFromTaskMMX copies a quota cooldown armed on the
// failed task's member/tier to the same owner + machine + runtime + model in
// every workspace, so the sibling workspace's scheduler also backs off.
func (s *TaskService) propagateMachineCooldownFromTaskMMX(ctx context.Context, qtx *db.Queries, task db.AgentTaskQueue) error {
	if s == nil || qtx == nil || !featureflags.MmxSharedConfigEnabled(ctx, s.FeatureFlags) {
		return nil
	}
	var runtimeID pgtype.UUID
	var model string
	var until pgtype.Timestamptz
	switch {
	case task.TierMemberID.Valid:
		member, err := qtx.GetModelTierMember(ctx, task.TierMemberID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("load tier member for machine cooldown: %w", err)
		}
		runtimeID, model, until = member.RuntimeID, member.Model, member.CooldownUntil
	case task.TierID.Valid:
		tier, err := qtx.GetModelTierByID(ctx, task.TierID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("load tier for machine cooldown: %w", err)
		}
		runtimeID, model, until = tier.RuntimeID, tier.Model, tier.CooldownUntil
	default:
		return nil
	}
	if !runtimeID.Valid || model == "" || !until.Valid || !until.Time.After(time.Now()) {
		return nil
	}
	if err := qtx.PropagateMMXMachineMemberCooldown(ctx, db.PropagateMMXMachineMemberCooldownParams{
		RuntimeID:     runtimeID,
		Model:         model,
		CooldownUntil: until,
	}); err != nil {
		return fmt.Errorf("propagate machine member cooldown: %w", err)
	}
	if err := qtx.PropagateMMXMachineTierCooldown(ctx, db.PropagateMMXMachineTierCooldownParams{
		RuntimeID:     runtimeID,
		Model:         model,
		CooldownUntil: until,
	}); err != nil {
		return fmt.Errorf("propagate machine tier cooldown: %w", err)
	}
	return nil
}

type mmxCooldownLookup struct {
	ctx   context.Context
	s     *TaskService
	cache map[string]pgtype.Timestamptz
}

func (s *TaskService) newMMXCooldownLookup(ctx context.Context) *mmxCooldownLookup {
	if s == nil || s.Queries == nil || !featureflags.MmxSharedConfigEnabled(ctx, s.FeatureFlags) {
		return nil
	}
	return &mmxCooldownLookup{ctx: ctx, s: s, cache: map[string]pgtype.Timestamptz{}}
}

func (l *mmxCooldownLookup) machineCooldown(runtimeID pgtype.UUID, model string) pgtype.Timestamptz {
	if l == nil || !runtimeID.Valid || model == "" {
		return pgtype.Timestamptz{}
	}
	key := util.UUIDToString(runtimeID) + "\x00" + model
	if cached, ok := l.cache[key]; ok {
		return cached
	}
	until, err := l.s.Queries.GetMMXMachineCooldownUntil(l.ctx, db.GetMMXMachineCooldownUntilParams{
		RuntimeID: runtimeID,
		Model:     model,
	})
	if err != nil {
		until = pgtype.Timestamptz{}
	}
	l.cache[key] = until
	return until
}

func (l *mmxCooldownLookup) apply(current pgtype.Timestamptz, runtimeID pgtype.UUID, model string, now time.Time) pgtype.Timestamptz {
	until := l.machineCooldown(runtimeID, model)
	if !until.Valid || !until.Time.After(now) {
		return current
	}
	if !current.Valid || until.Time.After(current.Time) {
		return until
	}
	return current
}

// applyMachineCooldownsMMX overlays the machine-wide cooldown (max over all
// workspaces on the same owner + machine + runtime + model) onto the resolved
// tier list and member maps in place. This covers copies and direct DB edits
// that predate propagation, and keeps the resolver's capacity checks honest
// across workspaces.
func (s *TaskService) applyMachineCooldownsMMX(ctx context.Context, tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember) {
	lookup := s.newMMXCooldownLookup(ctx)
	if lookup == nil {
		return
	}
	now := time.Now()
	for i := range tiers {
		tier := &tiers[i]
		tierID := util.UUIDToString(tier.ID)
		members := membersByTier[tierID]
		if len(members) == 0 && tier.RuntimeID.Valid && tier.Model != "" {
			tier.CooldownUntil = lookup.apply(tier.CooldownUntil, tier.RuntimeID, tier.Model, now)
		}
		for j := range members {
			member := &members[j]
			if !member.Enabled {
				continue
			}
			member.CooldownUntil = lookup.apply(member.CooldownUntil, member.RuntimeID, member.Model, now)
		}
		if len(members) > 0 {
			membersByTier[tierID] = members
		}
	}
}

// overlayMachineCooldownForTierMMX is the single-explicit-tier counterpart of
// applyMachineCooldownsMMX: it overlays the machine cooldown onto one tier and
// its explicitly requested member rows.
func (s *TaskService) overlayMachineCooldownForTierMMX(ctx context.Context, tier *db.ModelTier, members []db.ModelTierMember) {
	lookup := s.newMMXCooldownLookup(ctx)
	if lookup == nil {
		return
	}
	now := time.Now()
	if tier != nil && len(members) == 0 && tier.RuntimeID.Valid && tier.Model != "" {
		tier.CooldownUntil = lookup.apply(tier.CooldownUntil, tier.RuntimeID, tier.Model, now)
	}
	for i := range members {
		member := &members[i]
		if !member.Enabled {
			continue
		}
		member.CooldownUntil = lookup.apply(member.CooldownUntil, member.RuntimeID, member.Model, now)
	}
}
