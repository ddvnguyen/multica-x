package service

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/agentinvoke"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// M-499 slice 2. A Role is an agent-backed identity with no model/runtime
// configuration (M-501): at pick time the Role is authorized, then a tier is
// chosen from the Role's role-keyed tier list (M-497 model_tier_role, the data
// behind GET /tiers?role=). The existing tier resolver's eligibility, runtime,
// member-slot, cooldown and quality-floor helpers are reused unchanged; only
// the source of the candidate tier list differs from a use_tiers Agent.

// roleRunEnabled is true only for a Role row with the workspace flag on. Every
// Role-specific enqueue/restamp branch uses it so a flag-off Role-shaped row
// keeps the pre-M-510 Agent path (the M-501 spike depends on that).
func roleRunEnabled(ctx context.Context, s *TaskService, agent db.Agent) bool {
	return roleRunEnabledWithFlags(ctx, s.FeatureFlags, agent)
}

// roleRunEnabledWithFlags is the flag-only form used by the shared readiness
// predicate, which receives flags through RuntimeLookup rather than a service.
func roleRunEnabledWithFlags(ctx context.Context, flags *featureflag.Service, agent db.Agent) bool {
	return agent.Subtype == "role" &&
		featureflags.AgentRoleTypeEnabledForWorkspace(ctx, flags, util.UUIDToString(agent.WorkspaceID))
}

var (
	// errRoleUnavailable is the fail-closed outcome for a Role that is missing,
	// archived, of the wrong subtype, in the wrong workspace, or behind a flag
	// that is off. It is never masked by a fallback.
	errRoleUnavailable = errors.New("role is unavailable")
	// errRoleAccessDenied is the fail-closed outcome when the picking principal
	// cannot invoke the Role under the Role's own visibility rules. A Role never
	// inherits an implementing Agent's privileges.
	errRoleAccessDenied = errors.New("role is not accessible to this member")
)
var ErrRoleAccessDenied = errRoleAccessDenied

// roleTierCandidates loads the Role's auto-pickable tiers from the M-497
// role-keyed index and returns them ordered by that role's idx (then creation
// order, then id for a stable tie-break). Eligibility reads the role row's
// auto_pick (M-661): a tier is a candidate only when its row for this role
// says auto-pick, mirroring tier_resolve.go's tierRoleConfig rule. The tier
// row's own (OR-mirrored) auto_pick flag is deliberately NOT consulted.
// agent_tier selections are deliberately NOT consulted for a Role. The
// returned idx map is the role-specific order key used by the quality
// fallback's tie-break; the min_difficulty map is the M-888 difficulty gate.
func (s *TaskService) roleTierCandidates(ctx context.Context, workspaceID pgtype.UUID, roleKey string) ([]db.ModelTier, map[string]int32, map[string]int, error) {
	var none []db.ModelTier
	if roleKey == "" || s == nil || s.Queries == nil {
		return none, nil, nil, nil
	}
	indexRows, err := s.Queries.ListModelTierRolesByWorkspace(ctx, workspaceID)
	if err != nil {
		return none, nil, nil, err
	}
	autoPickByTier := make(map[string]bool)
	idxByTier := make(map[string]int32)
	minDifficultyByTier := make(map[string]int)
	for _, row := range indexRows {
		if row.Role == roleKey {
			idxByTier[util.UUIDToString(row.TierID)] = row.Idx
			autoPickByTier[util.UUIDToString(row.TierID)] = row.AutoPick
			minDifficultyByTier[util.UUIDToString(row.TierID)] = int(row.MinDifficulty)
		}
	}
	if len(idxByTier) == 0 {
		return none, nil, nil, nil
	}
	tiers, err := s.Queries.ListModelTiers(ctx, workspaceID)
	if err != nil {
		return none, nil, nil, err
	}
	candidates := make([]db.ModelTier, 0, len(idxByTier))
	for _, tier := range tiers {
		if !tier.Enabled || tier.ManualOnly {
			continue
		}
		id := util.UUIDToString(tier.ID)
		autoPick, ok := autoPickByTier[id]
		if !ok || !autoPick {
			continue
		}
		candidates = append(candidates, tier)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		ii, jj := idxByTier[util.UUIDToString(candidates[i].ID)], idxByTier[util.UUIDToString(candidates[j].ID)]
		if ii != jj {
			return ii < jj
		}
		if !candidates[i].CreatedAt.Time.Equal(candidates[j].CreatedAt.Time) {
			return candidates[i].CreatedAt.Time.Before(candidates[j].CreatedAt.Time)
		}
		return util.UUIDToString(candidates[i].ID) < util.UUIDToString(candidates[j].ID)
	})
	return candidates, idxByTier, minDifficultyByTier, nil
}

// roleAutoPickTiers returns the tier ids model_tier_role marks auto-pickable
// for roleKey (row.auto_pick), the same per-role flag roleTierCandidates
// filters on. A missing row is not auto-pickable.
func (s *TaskService) roleAutoPickTiers(ctx context.Context, workspaceID pgtype.UUID, roleKey string) (map[string]bool, error) {
	autoPick := make(map[string]bool)
	if roleKey == "" || s == nil || s.Queries == nil {
		return autoPick, nil
	}
	rows, err := s.Queries.ListModelTierRolesByWorkspace(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Role == roleKey && row.AutoPick {
			autoPick[util.UUIDToString(row.TierID)] = true
		}
	}
	return autoPick, nil
}

// roleMinDifficulty returns the min_difficulty the role row sets for one
// tier (M-888, M-1330). A missing row is 0 (Auto) — the same default the
// column carries.
func (s *TaskService) roleMinDifficulty(ctx context.Context, workspaceID pgtype.UUID, roleKey string, tierID pgtype.UUID) int {
	if roleKey == "" || s == nil || s.Queries == nil {
		return 0
	}
	rows, err := s.Queries.ListModelTierRolesByWorkspace(ctx, workspaceID)
	if err != nil {
		return 0
	}
	for _, row := range rows {
		if row.Role == roleKey && util.UUIDToString(row.TierID) == util.UUIDToString(tierID) {
			return int(row.MinDifficulty)
		}
	}
	return 0
}

// roleExplicitTier validates a forced pick for a Role. The named tier must be
// enabled, live in the Role's workspace and carry a row in the Role's role-keyed
// tier list (the role filter is NOT bypassed by a deliberate forced pick: a Role
// may only run on tiers configured for its tier-role). Manual-only tiers need a
// workspace owner requester. Anything else is errUnknownTier (blocked, no
// fallback), mirroring the Agent explicit-pick contract.
func (s *TaskService) roleExplicitTier(ctx context.Context, role db.Agent, roleKey string, tierID, requester pgtype.UUID) (db.ModelTier, error) {
	var none db.ModelTier
	if !tierID.Valid {
		return none, errUnknownTier
	}
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID: tierID, WorkspaceID: role.WorkspaceID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return none, errUnknownTier
		}
		return none, err
	}
	if !tier.Enabled {
		return none, errUnknownTier
	}
	indexRows, err := s.Queries.ListModelTierRolesByWorkspace(ctx, role.WorkspaceID)
	if err != nil {
		return none, err
	}
	inRoleList := false
	for _, row := range indexRows {
		if row.Role == roleKey && util.UUIDToString(row.TierID) == util.UUIDToString(tier.ID) {
			inRoleList = true
			break
		}
	}
	if !inRoleList {
		return none, errUnknownTier
	}
	if tier.ManualOnly && !s.isWorkspaceOwner(ctx, role.WorkspaceID, requester) {
		return none, errUnknownTier
	}
	return tier, nil
}

// ValidateExplicitRoleTier is the write-boundary guard for every explicit tier
// pick (tier_id on assign/chat/quick-create, `@Role#tier` in a comment). A
// plain Agent has no tier list, so it may never name one; a Role may only name
// a tier in its own role-keyed list regardless of the legacy use_tiers flag.
func (s *TaskService) ValidateExplicitRoleTier(ctx context.Context, agent db.Agent, tierID, requester pgtype.UUID) (db.ModelTier, error) {
	if !roleRunEnabled(ctx, s, agent) {
		return db.ModelTier{}, ErrTierPickRequiresRole
	}
	tier, err := s.roleExplicitTier(ctx, agent, normalizeTierRole(agent.TierRole.String), tierID, requester)
	if errors.Is(err, errUnknownTier) {
		return db.ModelTier{}, ErrExplicitTierUnavailable
	}
	return tier, err
}

// authorizeRoleForRun fails closed unless the Role is live, in the given
// workspace, and the picking principal may invoke it under the Role's OWN
// rules. Implementing Agents are never consulted.
//
// The verdict is agentinvoke.Allowed, the same one a regular Agent gets
// (M-1247), so the queue write agrees with the write boundary:
//   - a valid requester is the accountable human: the Role owner, or a
//     non-guest member on a public_to allow-list. Workspace owners and admins
//     keep their Role-level access on top of that.
//   - an invalid requester is an agent or system trigger with no human behind
//     it. Only a public_to Role with a workspace target admits it (MUL-3963);
//     private and member-scoped Roles stay closed. It grants nothing more:
//     manual-only tiers still need a workspace owner, and the run carries no
//     originator, so no owner MCP overlay.
func (s *TaskService) authorizeRoleForRun(ctx context.Context, role db.Agent, workspaceID, requester pgtype.UUID) error {
	if role.Subtype != "role" || role.ArchivedAt.Valid ||
		util.UUIDToString(role.WorkspaceID) != util.UUIDToString(workspaceID) ||
		!featureflags.AgentRoleTypeEnabledForWorkspace(ctx, s.FeatureFlags, util.UUIDToString(role.WorkspaceID)) {
		return errRoleUnavailable
	}
	actorType := "system"
	if requester.Valid {
		actorType = "member"
		member, err := s.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
			UserID: requester, WorkspaceID: role.WorkspaceID,
		})
		if err == nil && (member.Role == "owner" || member.Role == "admin") {
			return nil
		}
	}
	if agentinvoke.Allowed(ctx, s.Queries, role, actorType, util.UUIDToString(requester), "", util.UUIDToString(role.WorkspaceID)) {
		return nil
	}
	return errRoleAccessDenied
}

// rolePickRequester is the human a Role pick is authorized against when the
// immediate actor is not a member (M-597). An agent actor carries no member id —
// memberActorUserID deliberately refuses to turn an agent id into an accountable
// human — so the pick is judged by the resolved top-of-chain human originator,
// exactly as invokeAgentDecision judges an agent-initiated invocation. When no
// human resolves, the requester stays invalid and authorizeRoleForRun admits
// only a public_to workspace Role (M-1247).
func rolePickRequester(actorUserID, originatorUserID pgtype.UUID) pgtype.UUID {
	if actorUserID.Valid {
		return actorUserID
	}
	return originatorUserID
}

// resolveRoleTier auto-resolves the Role's tier using the role-keyed candidate
// list, reusing the Agent tier resolver's capacity/quality helpers verbatim.
func (s *TaskService) resolveRoleTier(ctx context.Context, role db.Agent, roleKey string, issueID pgtype.UUID, properties []byte) (tierResolution, error) {
	return s.resolveRoleTierWithOverride(ctx, role, roleKey, issueID, properties, TierTriggerOverride{})
}

// resolveRoleTierWithOverride is resolveRoleTier with the trigger override
// carried for M-935 warm-session affinity (thread filter and failover
// opt-out). Explicit overrides never reach here.
func (s *TaskService) resolveRoleTierWithOverride(ctx context.Context, role db.Agent, roleKey string, issueID pgtype.UUID, properties []byte, override TierTriggerOverride) (tierResolution, error) {
	var none tierResolution
	candidates, idxByTier, minDifficultyByTier, err := s.roleTierCandidates(ctx, role.WorkspaceID, roleKey)
	if err != nil {
		return none, err
	}
	if len(candidates) == 0 {
		return none, errNoTierCapacity
	}
	important, complex := 1, 1
	if issueID.Valid {
		important, complex = s.difficultyFromIssue(ctx, role.WorkspaceID, issueID, properties)
	}
	required := requiredTierQuality(roleKey, important, complex)
	difficulty := taskDifficulty(important, complex)
	minDiffOf := func(t db.ModelTier) int {
		return minDifficultyByTier[util.UUIDToString(t.ID)]
	}
	idxOf := func(t db.ModelTier) int32 { return idxByTier[util.UUIDToString(t.ID)] }
	// M-888/M-1330: explicit 1..5 is a hard gate; Auto (0) tiers failing
	// their quality-derived floor are deferred, never dropped.
	empirical := s.tierEmpiricalLookup(ctx, role.WorkspaceID)
	autoFloorOf := tierAutoFloorFunc(empirical)
	eligible, deferred := gateTiersByMinDifficulty(candidates, difficulty, minDiffOf, autoFloorOf)
	sortTiersByCostThenIdx(eligible, idxOf)
	sortTiersByCostThenIdx(deferred, idxOf)
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, concatTiers(eligible, deferred))
	// M-1079: failover exclusions remove failed members/tiers from every
	// path below (warm list, bound identity, fresh ladder, fallback).
	candidates, membersByTier = filterExcludedTierMembers(override, candidates, membersByTier)
	allowedTiers := tierSet(candidates)
	eligible = keepTiersInSet(eligible, allowedTiers)
	deferred = keepTiersInSet(deferred, allowedTiers)
	all := concatTiers(eligible, deferred)
	// M-959: re-rank by effective routing cost (open hour leases route at
	// sunk cost 0; cold hour tiers route at their credit cost).
	// M-1331: block cold-starting paid hour_quota windows on routine/trivial
	// tasks (difficulty < 3), and prioritize packing hard/important cards into
	// active warm windows with >10m remaining.
	leases := s.hourQuotaLeaseMap(ctx, all, membersByTier)
	leaseOf := func(t db.ModelTier) *LeaseStats { return leases[util.UUIDToString(t.ID)] }
	costOf := s.effectiveCostOfWithLeases(leases)
	sortTiersByEffectiveCost(eligible, idxOf, costOf)
	sortTiersByEffectiveCost(deferred, idxOf, costOf)
	eligible = prioritizePackableHourQuota(eligible, leaseOf, difficulty)
	deferred = prioritizePackableHourQuota(deferred, leaseOf, difficulty)
	eligible = filterColdHourQuotaForDifficulty(eligible, leaseOf, difficulty)
	deferred = filterColdHourQuotaForDifficulty(deferred, leaseOf, difficulty)
	all = concatTiers(eligible, deferred)
	now := time.Now()
	// M-1066: warm reuse is checked before thread preference, cold binding
	// and the fresh ladder (see applyRoleTierResolution / the thread path).
	if res, ok := s.warmFirstResolution(ctx, role, issueID, override, candidates, membersByTier, runtimes); ok {
		return res, nil
	}
	// M-958: reuse the Role's bound tier on this issue before re-ranking;
	// only an explicit pick or an unhealthy bound tier goes to the ladder.
	// idxByTier holds every tier in the Role's list, including rows with
	// auto_pick=false, so a non-auto-pick bound tier stays admitted while a
	// tier removed from the Role does not.
	memberOf := func(t db.ModelTier) bool {
		_, ok := idxByTier[util.UUIDToString(t.ID)]
		return ok
	}
	// M-1190: a tier whose daemon can start the run beats one that would queue.
	if res, ok := s.preferFreeDaemon(ctx, runtimes, func(pool map[string]db.AgentRuntime, openOnly bool) (tierResolution, bool) {
		// The bound step may add its own runtime to the map it is given, so it
		// gets a copy and, in the free-daemon pass, its pick is checked.
		if res, ok := s.boundTierResolution(ctx, role, issueID, override, all, membersByTier, maps.Clone(pool), required, now, difficulty, minDiffOf, memberOf); ok &&
			(!openOnly || res.isWarmResume || !s.runtimeDaemonFull(ctx, res.runtimeID)) {
			return res, true
		}
		if av, ok := firstTierMemberWithCapacity(ctx, s.FeatureFlags, s.Queries, qualifyingTiers(eligible, required), membersByTier, pool, now); ok {
			return tierResolutionForMember(av, false, !av.tier.Quality.Valid), true
		}
		// M-1330: deferred Auto tiers that meet the quality floor run before
		// the below-floor fallback.
		if av, ok := firstTierMemberWithCapacity(ctx, s.FeatureFlags, s.Queries, qualifyingTiers(deferred, required), membersByTier, pool, now); ok {
			return tierResolutionForMember(av, false, !av.tier.Quality.Valid), true
		}
		if av, ok := fallbackTierMember(ctx, s.FeatureFlags, s.Queries, all, membersByTier, pool, required, now, idxOf, costOf); ok {
			return tierResolutionForMember(av, true, !av.tier.Quality.Valid), true
		}
		return none, false
	}); ok {
		return res, nil
	}
	return none, errNoTierCapacity
}

// roleThreadTierResolution resolves the M-662 soft thread-tier preference.
// Preference order: this Role's latest tiered run in the same thread, else the
// thread's latest explicit #tier pick. Lists are newest-first, so the first
// match wins. The
// candidate is validated exactly like an explicit Role pick (enabled, in the
// Role's role-keyed list, manual-only gated on the comment author) and stamped
// through the ordinary member-capacity path. A candidate that is manual for
// this Role (model_tier_role.auto_pick=false, M-783) is only kept when this
// Role itself picked it explicitly in this thread; another agent's explicit
// #tier or this Role's earlier auto run must not promote it, or the soft
// preference would bypass the per-role gate roleTierCandidates enforces. A
// tier-level manual-only candidate (model_tier.manual_only, M-798) is only
// kept when this Role itself picked it explicitly in this thread AND the
// waking comment's author is a member who passes the same workspace-owner
// gate roleExplicitTier applies: an untagged member reply then continues the
// conversation on the tier the owner chose, while an agent-authored comment
// (no ThreadAuthorID), a non-owner author, or a non-explicit thread history
// (M-779) still falls through. Any failure returns ok=false and the caller
// falls back to the auto resolver — a soft preference never parks or fails an
// enqueue on its own.
func (s *TaskService) roleThreadTierResolution(ctx context.Context, role db.Agent, roleKey string, issueID pgtype.UUID, properties []byte, override TierTriggerOverride) (tierResolution, bool) {
	var none tierResolution
	if s == nil || s.Queries == nil || !override.ThreadCommentID.Valid {
		return none, false
	}
	root, err := s.Queries.GetCommentThreadRootID(ctx, override.ThreadCommentID)
	if err != nil || !root.Valid {
		return none, false
	}
	tasks, err := s.Queries.ListTasksByIssue(ctx, issueID)
	if err != nil {
		return none, false
	}
	rootID := util.UUIDToString(root)
	triggerID := util.UUIDToString(override.ThreadCommentID)
	roleID := util.UUIDToString(role.ID)
	autoPickTiers, autoPickErr := s.roleAutoPickTiers(ctx, role.WorkspaceID, roleKey)
	if autoPickErr != nil {
		return none, false
	}
	// keep reports whether a thread task may feed the preference: this Role's
	// own explicit pick always can; any other task only when the tier is
	// auto-pickable for this Role.
	keep := func(t db.AgentTaskQueue) bool {
		if t.TierExplicit && util.UUIDToString(t.AgentID) == roleID {
			return true
		}
		return autoPickTiers[util.UUIDToString(t.TierID)]
	}
	inThread := func(t db.AgentTaskQueue) bool {
		if !t.CommentThreadID.Valid || util.UUIDToString(t.CommentThreadID) != rootID {
			return false
		}
		// Wakeup tasks carry a wakeup config id in comment_thread_id (migration
		// 516), never a comment root; the equality above already excludes them.
		// Keep the explicit guard too so a future column change cannot pull a
		// wakeup run into a comment thread's tier history.
		if bytes.Contains(t.Context, []byte("wakeup_id")) {
			return false
		}
		return !t.TriggerCommentID.Valid || util.UUIDToString(t.TriggerCommentID) != triggerID
	}
	newestTask := func(rows []db.AgentTaskQueue) (db.AgentTaskQueue, bool) {
		if len(rows) == 0 {
			return db.AgentTaskQueue{}, false
		}
		sort.Slice(rows, func(i, j int) bool {
			if !rows[i].CreatedAt.Time.Equal(rows[j].CreatedAt.Time) {
				return rows[i].CreatedAt.Time.After(rows[j].CreatedAt.Time)
			}
			return util.UUIDToString(rows[i].ID) > util.UUIDToString(rows[j].ID)
		})
		return rows[0], true
	}
	var roleRuns, explicitPicks []db.AgentTaskQueue
	for _, task := range tasks {
		if !inThread(task) || !task.TierID.Valid {
			continue
		}
		if util.UUIDToString(task.AgentID) == roleID && keep(task) {
			roleRuns = append(roleRuns, task)
		}
		if task.TierExplicit && keep(task) {
			explicitPicks = append(explicitPicks, task)
		}
	}
	candidateTask, ok := newestTask(roleRuns)
	// Step 2: the thread's latest explicit #tier pick. It may belong to a
	// different Role or Agent; roleExplicitTier below rejects anything outside
	// this Role's list.
	if !ok {
		candidateTask, ok = newestTask(explicitPicks)
	}
	if !ok || !candidateTask.TierID.Valid {
		return none, false
	}
	// M-1079: a failover replacement must never re-pick a member/tier an
	// earlier hop already failed on, even when thread history points at
	// it. Falling through to the auto resolver (which applies the same
	// exclusions) keeps the turn moving on a healthy route.
	if override.excludesTierMember(candidateTask.TierID, candidateTask.TierMemberID) {
		return none, false
	}
	// M-798: a manual-only tier may only be carried by this Role's own
	// explicit pick in this thread. keep() already restricts manual
	// candidates to that shape, but record it explicitly: the tier-level
	// manual gate below must not promote an auto run or another agent's pick.
	candidateExplicitOwn := candidateTask.TierExplicit && util.UUIDToString(candidateTask.AgentID) == roleID
	candidate := candidateTask.TierID
	tier, err := s.roleExplicitTier(ctx, role, roleKey, candidate, override.ThreadAuthorID)
	if err != nil {
		return none, false
	}
	// Manual-only tiers (M-779) must never be auto-promoted on an untagged
	// trigger — except (M-798) when the candidate is this Role's own explicit
	// pick in this thread and the waking comment's author is a member who
	// passes the same workspace-owner gate roleExplicitTier just applied:
	// the explicit pick proved the tier is the thread's chosen one, and the
	// owner-gated author check proves a human is spending it again. An
	// agent-authored comment (no ThreadAuthorID), a non-owner author, or a
	// candidate that is not this Role's own explicit pick still falls through.
	if tier.ManualOnly {
		if !(candidateExplicitOwn && override.ThreadAuthorID.Valid &&
			s.isWorkspaceOwner(ctx, role.WorkspaceID, override.ThreadAuthorID)) {
			return none, false
		}
	}
	// M-888: stickiness is a preference, not a bypass. Re-check the quality
	// floor and the role's min_difficulty for a fresh pick; a thread that got
	// harder escalates. M-1066: an open warm session is not a fresh pick, so
	// those gates do not evict it (the Owner accepted this tradeoff).
	important, complex := 1, 1
	if issueID.Valid {
		important, complex = s.difficultyFromIssue(ctx, role.WorkspaceID, issueID, properties)
	}
	// A failover replacement bypasses warmth entirely; it must also keep
	// the fresh gates instead of inheriting a warm session's exemption.
	if override.ignoresWarmSession() || !s.tierHasWarmSession(ctx, role, tier, issueID, override.ThreadCommentID) {
		if required := requiredTierQuality(roleKey, important, complex); required > 0 &&
			tierEffectiveQuality(tier) < required {
			return none, false
		}
		if minDiff := s.roleMinDifficulty(ctx, role.WorkspaceID, roleKey, tier.ID); taskDifficulty(important, complex) < minDiff {
			return none, false
		}
		// M-1331: thread preference must not cold-start a paid hour_quota
		// window on a routine/trivial task; fall through to the auto resolver
		// so it routes to a free/overflow tier (or keeps paid if nothing else
		// is eligible).
		if isPaidHourQuota(tier.CostModel, tier.CostConfig) {
			membersByTier, _ := s.batchTierMembersAndRuntimes(ctx, []db.ModelTier{tier})
			lease := s.openHourQuotaLease(ctx, tier, membersByTier[util.UUIDToString(tier.ID)])
			if BlockHourQuotaColdStart(tier.CostModel, tier.CostConfig, lease, taskDifficulty(important, complex)) {
				return none, false
			}
		}
	}
	res, err := s.stampExplicitTierWarm(ctx, role, tier, issueID, override.ThreadCommentID, override.ignoresWarmSession())
	if err != nil {
		return none, false
	}
	// M-1079: the stamp may have chosen a different (excluded) member of
	// the candidate tier than the thread task ran on; never hand it back.
	if override.excludesTierMember(res.tierID, res.memberID) {
		return none, false
	}
	// M-1190: an inherited auto tier is not worth queueing for. An explicit
	// pick and a warm session are.
	if !res.isWarmResume && !candidateTask.TierExplicit {
		if s.runtimeDaemonFull(ctx, res.runtimeID) {
			return none, false
		}
	}
	return res, true
}

// applyRoleTierResolution is the single decision point for a Role pick. It is
// used at enqueue and again on restamp, so authorization and forced-tier
// validation are rechecked whenever a queued row retries. Forced picks park on
// their own tier (no fallback); auto picks park when no candidate has capacity.
// A one-off runtime+model override, or a preset naming another agent, cannot
// bypass the Role's tier.
func (s *TaskService) applyRoleTierResolution(ctx context.Context, role db.Agent, workspaceID, issueID pgtype.UUID, properties []byte, override TierTriggerOverride) (res tierResolution, parked pgtype.Bool, queuedOnly bool, err error) {
	return s.applyRoleTierResolutionForConversation(ctx, role, workspaceID,
		tierConversationScope{issueID: issueID}, properties, override)
}

// applyRoleTierResolutionUnpinned is the same Role decision point for
// issue and chat conversations (M-1067). A chat scope has no issue, so the
// issue-specific difficulty, thread and binding paths keep their legacy
// no-issue behavior while warm-first resolves the chat session instead.
func (s *TaskService) applyRoleTierResolutionUnpinned(ctx context.Context, role db.Agent, workspaceID pgtype.UUID, scope tierConversationScope, properties []byte, override TierTriggerOverride) (res tierResolution, parked pgtype.Bool, queuedOnly bool, err error) {
	var none tierResolution
	issueID := scope.issueID
	if err := s.authorizeRoleForRun(ctx, role, workspaceID, override.Requester); err != nil {
		return none, pgtype.Bool{}, false, err
	}
	if !role.TierRole.Valid || role.TierRole.String == "" {
		return none, pgtype.Bool{}, false, errRoleUnavailable
	}
	roleKey := normalizeTierRole(role.TierRole.String)
	if !tierRoleKeyPattern.MatchString(roleKey) {
		return none, pgtype.Bool{}, false, errRoleUnavailable
	}

	if override.PresetID.Valid {
		// M-648: a preset bound to a Role is an explicit pick of its tier
		// under the Role rules checked below (role-keyed list, enabled,
		// manual-only owner gate, Role access), with no fallback to another
		// tier. A preset naming another agent, or one without a tier, is
		// not a pick of this Role.
		if !override.PresetAgentID.Valid || util.UUIDToString(override.PresetAgentID) != util.UUIDToString(role.ID) {
			return none, pgtype.Bool{}, false, errUnknownTier
		}
		if !override.TierID.Valid {
			return none, pgtype.Bool{}, false, errUnknownTier
		}
	}
	if override.RuntimeID.Valid {
		// A Role has no model/runtime config, so a raw override can never
		// name the run's route.
		return none, pgtype.Bool{}, false, errUnknownTier
	}
	if override.TierID.Valid {
		tier, terr := s.roleExplicitTier(ctx, role, roleKey, override.TierID, override.Requester)
		if terr == nil {
			stamp, serr := s.stampExplicitTierWarm(ctx, role, tier, issueID, override.ThreadCommentID, override.ignoresWarmSession())
			if serr == nil {
				return stamp, pgtype.Bool{}, false, nil
			}
			if !errors.Is(serr, errNoExplicitTierCapacity) {
				return none, pgtype.Bool{}, false, serr
			}
			// Park with the forced tier stamped so the row is visible and
			// claims as the Role once a member slot frees on restamp.
			return tierResolution{
				modelOverride:     pgtype.Text{String: tier.Model, Valid: tier.Model != ""},
				thinkingLevel:     tierTextOrNull(tier.ThinkingLevel),
				serviceTier:       tierTextOrNull(tier.ServiceTier),
				tierID:            tier.ID,
				qualityUnverified: !tier.Quality.Valid,
			}, pgtype.Bool{Bool: true, Valid: true}, true, nil
		}
		return none, pgtype.Bool{}, false, terr
	}

	// M-1066 N1: hoist warmFirstResolution once before the thread preference
	// and the fresh ladder, so an open warm session is reused instead of
	// re-deriving it in roleThreadTierResolution and resolveRoleTierWithOverride.
	if (scope.issueID.Valid || scope.chatSessionID.Valid) && !override.ignoresWarmSession() && !override.TierID.Valid && !override.PresetID.Valid {
		candidates, idxByTier, minDifficultyByTier, cerr := s.roleTierCandidates(ctx, role.WorkspaceID, roleKey)
		if cerr == nil && len(candidates) > 0 {
			important, complex := s.difficultyFromIssue(ctx, role.WorkspaceID, issueID, properties)
			difficulty := taskDifficulty(important, complex)
			minDiffOf := func(t db.ModelTier) int { return minDifficultyByTier[util.UUIDToString(t.ID)] }
			idxOf := func(t db.ModelTier) int32 { return idxByTier[util.UUIDToString(t.ID)] }
			empirical := s.tierEmpiricalLookup(ctx, role.WorkspaceID)
			eligible, deferred := gateTiersByMinDifficulty(candidates, difficulty, minDiffOf, tierAutoFloorFunc(empirical))
			sortTiersByCostThenIdx(eligible, idxOf)
			sortTiersByCostThenIdx(deferred, idxOf)
			membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, concatTiers(eligible, deferred))
			sortTiersByEffectiveCost(eligible, idxOf, s.effectiveCostOf(ctx, membersByTier))
			sortTiersByEffectiveCost(deferred, idxOf, s.effectiveCostOf(ctx, membersByTier))
			if res, ok := s.warmFirstForConversation(ctx, role, scope, override, candidates, membersByTier, runtimes); ok {
				return res, pgtype.Bool{}, false, nil
			}
		}
	}

	// M-662: a Role woken by a comment in a thread soft-prefers that thread's
	// tier. This sits after explicit picks (which still win and park without
	// fallback) and before the auto resolver. Any reason the preference cannot
	// be used — disabled tier, outside the Role's list, manual-only without an
	// owner author, or no claimable member — falls through to the auto
	// resolver; it never parks or fails the enqueue on its own.
	if override.ThreadCommentID.Valid {
		if res, ok := s.roleThreadTierResolution(ctx, role, roleKey, issueID, properties, override); ok {
			// M-935/M-1009: the thread keeps its tier choice; member
			// affinity (warm session member when healthy) already ran
			// inside roleThreadTierResolution's warm-aware stamp.
			return res, pgtype.Bool{}, false, nil
		}
	}

	resolved, rerr := s.resolveRoleTierWithOverride(ctx, role, roleKey, issueID, properties, override)
	if rerr == nil {
		return resolved, pgtype.Bool{}, false, nil
	}
	if errors.Is(rerr, errNoTierCapacity) {
		return none, pgtype.Bool{Bool: true, Valid: true}, true, nil
	}
	return none, pgtype.Bool{}, false, rerr
}
