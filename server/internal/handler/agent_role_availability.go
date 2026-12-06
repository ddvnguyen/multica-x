package handler

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// roleAvailabilityRank orders the coarse liveness buckets so a fold can keep
// the strongest signal across every member runtime of every role-keyed tier.
var roleAvailabilityRank = map[string]int{
	"offline":  0,
	"unstable": 1,
	"online":   2,
}

// loadRoleRuntimeAvailability projects a coarse liveness bucket onto runtime-less
// Agent-Roles. A Role has no runtime bound by construction (M-510): its runtime
// is chosen from its role-keyed tiers at enqueue. Clients derive presence from a
// bound runtime row, so with no row every Role would otherwise read "offline"
// (derive-presence.ts falls back to runtime_availability, then to "offline").
//
// This projection is deliberately independent of the viewer role: unlike a
// bound agent's runtime, a Role has no runtime row a privileged viewer could
// read directly, and the only thing crossing the wire here is the three-state
// bucket — no status detail, device, owner or credential fields.
//
// Plain Agents and flag-off or archived Roles are left untouched: they are not
// in the result map and keep exactly their previous response shape.
func (h *Handler) loadRoleRuntimeAvailability(
	ctx context.Context,
	agents []db.Agent,
	workspaceID string,
	now time.Time,
) (map[string]string, error) {
	result := make(map[string]string)
	if workspaceID == "" ||
		!featureflags.AgentRoleTypeEnabledForWorkspace(ctx, h.FeatureFlags, workspaceID) {
		return result, nil
	}

	agentIDs := make([]pgtype.UUID, 0, len(agents))
	roleKeys := make([]string, 0, len(agents))
	seen := make(map[string]struct{}, len(agents))
	for _, agent := range agents {
		// A Role that still carries a runtime binding keeps the ordinary
		// runtime-driven projection; only the runtime-less shape needs this one.
		if agent.Subtype != "role" || agent.ArchivedAt.Valid ||
			agent.RuntimeID.Valid || !agent.TierRole.Valid {
			continue
		}
		roleKey := canonicalTierRole(agent.TierRole.String)
		if !validTierRoleKey(roleKey) {
			continue
		}
		agentID := uuidToString(agent.ID)
		if agentID == "" {
			continue
		}
		if _, duplicate := seen[agentID]; duplicate {
			continue
		}
		seen[agentID] = struct{}{}
		agentIDs = append(agentIDs, agent.ID)
		roleKeys = append(roleKeys, roleKey)
		// A Role with no enabled tiers, no members, or no reachable runtime is
		// offline — the query only adds rows for the runtimes that do exist.
		result[agentID] = "offline"
	}
	if len(agentIDs) == 0 {
		return result, nil
	}

	signals, err := h.Queries.ListRoleRuntimeSignals(ctx, db.ListRoleRuntimeSignalsParams{
		WorkspaceID: parseUUID(workspaceID),
		AgentIds:    agentIDs,
		RoleKeys:    roleKeys,
	})
	if err != nil {
		return nil, err
	}
	for _, signal := range signals {
		mergeRoleRuntimeSignal(result, uuidToString(signal.AgentID), signal, now)
	}
	return result, nil
}

// mergeRoleRuntimeSignal keeps the strongest liveness bucket seen so far for
// an eligible Role. Signals for agents that are not in the result map (a stale
// tier row from another role key, for example) are ignored.
func mergeRoleRuntimeSignal(
	result map[string]string,
	agentID string,
	signal db.ListRoleRuntimeSignalsRow,
	now time.Time,
) {
	if _, eligible := result[agentID]; !eligible {
		return
	}
	availability := deriveRuntimeAvailability(
		signal.RuntimeStatus,
		signal.RuntimeLastSeenAt,
		now,
	)
	if roleAvailabilityRank[availability] > roleAvailabilityRank[result[agentID]] {
		result[agentID] = availability
	}
}

// roleRunEnabledForAgent reports whether a runtime-less agent qualifies as a
// flag-enabled Role (M-756 gap-1). It mirrors the exemption in
// service.AgentReadiness: a Role whose workspace has the AgentRoleType flag
// enabled is eligible for task routing even without a RuntimeID binding.
func (h *Handler) roleRunEnabledForAgent(ctx context.Context, agent db.Agent) bool {
	if agent.Subtype != "role" {
		return false
	}
	return featureflags.AgentRoleTypeEnabledForWorkspace(ctx, h.FeatureFlags, uuidToString(agent.WorkspaceID))
}
