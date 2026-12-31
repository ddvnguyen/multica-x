package handler

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// RoleRouteMemberResponse is one tier member's claimable state as consumed by
// the orch-sweep `role_route_ready` probe (M-588 B1d/G1, moct#55). Unknown or
// unbound runtimes report runtime_status "unknown" with no last-seen time and
// zero free slots so the probe fails closed on them.
type RoleRouteMemberResponse struct {
	RuntimeID         *string `json:"runtime_id"`
	// RuntimeName is the runtime's display name (custom name when set, else
	// the daemon-proposed name). Display metadata for the agent tooltip; the
	// probe ignores it.
	RuntimeName       string  `json:"runtime_name,omitempty"`
	RuntimeStatus     string  `json:"runtime_status"`
	RuntimeLastSeenAt *string `json:"runtime_last_seen_at"`
	// Member-level cooldown (M-661): the resolver skips a cooling member even
	// when its tier is not cooling, so the probe needs this timestamp too.
	CooldownUntil *string `json:"cooldown_until"`
	FreeSlots     int64   `json:"free_slots"`
}

// RoleRouteTierResponse is one role-keyed tier. Disabled, manual-only and
// cooling tiers are included verbatim — eligibility is the probe's decision,
// not this endpoint's — so the sweep can tell "no eligible tier" apart from
// "no online runtime" and "no capacity".
type RoleRouteTierResponse struct {
	TierID        string                    `json:"tier_id,omitempty"`
	Name          string                    `json:"name"`
	Model         string                    `json:"model,omitempty"`
	Enabled       bool                      `json:"enabled"`
	ManualOnly    bool                      `json:"manual_only"`
	CooldownUntil *string                   `json:"cooldown_until"`
	Members       []RoleRouteMemberResponse `json:"members"`
}

// RoleRouteResponse is the read-only route snapshot for one Role. The Role's
// own status/runtime_bound are deliberately absent: a Role is offline and
// unbound by construction and still routable through its tier members.
type RoleRouteResponse struct {
	FlagOn bool                    `json:"flag_on"`
	Tiers  []RoleRouteTierResponse `json:"tiers"`
}

// GetAgentRoleRoute serves GET /api/agents/{id}/role-route.
//
// Read-only: the workspace Role-routing flag plus the Role's role-keyed tier
// list (model_tier_role) with each tier's members, member runtime state and
// free slots (provider slots minus active runs). Workspace member auth only,
// no writes. Unknown agents, non-Role agents and archived Roles are 404 so
// the CLI fails non-zero; a Role with no tier_role key reports flag_on with
// an empty tier list (fail-closed downstream, not an error here).
func (h *Handler) GetAgentRoleRoute(w http.ResponseWriter, r *http.Request) {
	agent, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if agent.Subtype != "role" || agent.ArchivedAt.Valid {
		writeError(w, http.StatusNotFound, "role not found")
		return
	}
	workspaceID := uuidToString(agent.WorkspaceID)
	userID := requestUserID(r)
	actorType, actorID := h.resolveActor(r, userID, workspaceID)
	if !h.canAccessPrivateAgent(r.Context(), agent, actorType, actorID, workspaceID) {
		writeError(w, http.StatusForbidden, "you do not have access to this role")
		return
	}

	ctx := r.Context()
	resp := RoleRouteResponse{
		FlagOn: featureflags.AgentRoleTypeEnabledForWorkspace(ctx, h.FeatureFlags, workspaceID),
		Tiers:  []RoleRouteTierResponse{},
	}
	roleKey := ""
	if agent.TierRole.Valid {
		roleKey = canonicalTierRole(agent.TierRole.String)
		if !validTierRoleKey(roleKey) {
			roleKey = ""
		}
	}
	if roleKey == "" {
		writeJSON(w, http.StatusOK, resp)
		return
	}

	indexRows, err := h.Queries.ListModelTierRolesByWorkspace(ctx, agent.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load role tier list")
		return
	}
	autoPickByTier := make(map[string]bool, len(indexRows))
	idxByTier := make(map[string]int32, len(indexRows))
	for _, row := range indexRows {
		if row.Role == roleKey {
			idxByTier[uuidToString(row.TierID)] = row.Idx
			autoPickByTier[uuidToString(row.TierID)] = row.AutoPick
		}
	}
	tiers, err := h.Queries.ListModelTiers(ctx, agent.WorkspaceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load tiers")
		return
	}
	candidates := make([]db.ModelTier, 0, len(idxByTier))
	for _, tier := range tiers {
		if _, ok := idxByTier[uuidToString(tier.ID)]; ok {
			candidates = append(candidates, tier)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ii, jj := idxByTier[uuidToString(candidates[i].ID)], idxByTier[uuidToString(candidates[j].ID)]
		if ii != jj {
			return ii < jj
		}
		if !candidates[i].CreatedAt.Time.Equal(candidates[j].CreatedAt.Time) {
			return candidates[i].CreatedAt.Time.Before(candidates[j].CreatedAt.Time)
		}
		return uuidToString(candidates[i].ID) < uuidToString(candidates[j].ID)
	})

	membersByTier := make(map[string][]db.ModelTierMember, len(candidates))
	runtimeIDs := make(map[string]pgtype.UUID)
	for _, tier := range candidates {
		tid := uuidToString(tier.ID)
		members, err := h.Queries.ListEnabledModelTierMembersByTier(ctx, tier.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load tier members")
			return
		}
		if len(members) == 0 && tier.RuntimeID.Valid {
			// Legacy tier without members: the tier-level runtime carries
			// capacity exactly as the resolver's tierCapacity fallback.
			members = []db.ModelTierMember{{
				TierID:        tier.ID,
				RuntimeID:     tier.RuntimeID,
				ProviderSlots: tier.ProviderSlots,
				CooldownUntil: tier.CooldownUntil,
				Enabled:       true,
			}}
		}
		membersByTier[tid] = members
		for _, m := range members {
			if m.RuntimeID.Valid {
				runtimeIDs[uuidToString(m.RuntimeID)] = m.RuntimeID
			}
		}
	}
	runtimes := map[string]db.AgentRuntime{}
	if len(runtimeIDs) > 0 {
		ids := make([]pgtype.UUID, 0, len(runtimeIDs))
		for _, id := range runtimeIDs {
			ids = append(ids, id)
		}
		rows, err := h.Queries.GetAgentRuntimes(ctx, ids)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load runtimes")
			return
		}
		for _, rt := range rows {
			runtimes[uuidToString(rt.ID)] = rt
		}
	}

	for _, tier := range candidates {
		tid := uuidToString(tier.ID)
		out := RoleRouteTierResponse{
			TierID:  tid,
			Name:    tier.Name,
			Model:   tier.Model,
			Enabled: tier.Enabled,
			// Per-role auto-pick (M-661 rework): a tier the Role's own row
			// marks manual-only is manual-only FOR THIS ROLE even when the
			// tier-wide flag says auto. Otherwise the probe calls the route
			// ready and the resolver returns errNoTierCapacity.
			ManualOnly: tier.ManualOnly || !autoPickByTier[tid],
			Members:    []RoleRouteMemberResponse{},
		}
		if tier.CooldownUntil.Valid {
			s := tier.CooldownUntil.Time.UTC().Format(time.RFC3339)
			out.CooldownUntil = &s
		}
		for _, m := range membersByTier[uuidToString(tier.ID)] {
			member, err := h.roleRouteMember(ctx, m, runtimes)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "failed to load runtime capacity")
				return
			}
			out.Members = append(out.Members, member)
		}
		resp.Tiers = append(resp.Tiers, out)
	}
	writeJSON(w, http.StatusOK, resp)
}

// runtimeDisplayName mirrors the daemon/UI display name: the user's custom
// alias when set, else the daemon-proposed name.
func runtimeDisplayName(rt db.AgentRuntime) string {
	if rt.CustomName.Valid {
		if custom := strings.TrimSpace(rt.CustomName.String); custom != "" {
			return custom
		}
	}
	return rt.Name
}

// roleRouteMember renders one member's claimable state. Free slots are the
// member's provider slots (at least one) minus active runs on its runtime; a
// member with no resolvable runtime reports "unknown" with zero free slots.
// A cooling member keeps its runtime fields and reports its cooldown with
// zero free slots (M-661 rework), matching the resolver's memberCapacity
// skip: the probe must read no_capacity, not no_online_runtime. A
// capacity-count error is returned so the caller fails closed with a 500.
func (h *Handler) roleRouteMember(ctx context.Context, m db.ModelTierMember, runtimes map[string]db.AgentRuntime) (RoleRouteMemberResponse, error) {
	out := RoleRouteMemberResponse{RuntimeStatus: "unknown"}
	cooling := m.CooldownUntil.Valid && m.CooldownUntil.Time.After(time.Now())
	if cooling {
		s := m.CooldownUntil.Time.UTC().Format(time.RFC3339)
		out.CooldownUntil = &s
	}
	if m.RuntimeID.Valid {
		s := uuidToString(m.RuntimeID)
		out.RuntimeID = &s
		if rt, ok := runtimes[s]; ok {
			out.RuntimeName = runtimeDisplayName(rt)
			out.RuntimeStatus = rt.Status
			seen := rt.UpdatedAt
			if rt.LastSeenAt.Valid {
				seen = rt.LastSeenAt
			}
			if seen.Valid {
				s := seen.Time.UTC().Format(time.RFC3339)
				out.RuntimeLastSeenAt = &s
			}
			// M-887: the probe shares the resolver's capacity formula, so
			// free_slots counts the member's own stamped runs and respects
			// the runtime's host-wide max_concurrent_tasks. M-897: the shared
			// formula counts queued non-parked backlog alongside active runs,
			// so a tier buried under unclaimed stamps reports no free slot.
			free, err := service.MemberFreeSlots(ctx, h.FeatureFlags, h.Queries, m, rt)
			if err != nil {
				return RoleRouteMemberResponse{}, err
			}
			if !cooling && free > 0 {
				out.FreeSlots = free
			}
		}
	}
	return out, nil
}
