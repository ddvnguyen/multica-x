package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/pkg/featureflag"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// tierResolution is the enqueue-time stamp an agent with use_tiers writes on
// its task row (M-351). runtime_id routes the claim; the overrides ride the
// daemon claim response so the row is self-describing after a rebind.
type tierResolution struct {
	runtimeID     pgtype.UUID
	modelOverride pgtype.Text
	thinkingLevel pgtype.Text
	serviceTier   pgtype.Text
	tierID        pgtype.UUID
	memberID      pgtype.UUID
	hasCapacity   bool
	// M-423: floor missed (fallback stamp) / stamped tier has no measured
	// quality (unknown). Both ride the task row for the run badge.
	qualityFallback      bool
	qualityUnverified    bool
	presetFallbackReason string
	// M-958: the resolver matched a still-warm session on the stamped member.
	// A warm row may use the member's resume_concurrency burst at claim time
	// and may queue pinned to the member until warmWaitUntil (cache expiry).
	isWarmResume  bool
	warmWaitUntil pgtype.Timestamptz
}

// errNoTierCapacity signals "agent uses tiers but no selected tier has a free
// provider slot right now". Callers keep the task queued (retry on the next
// capacity change), never fail it: a full tier is backpressure, not an error.
var errNoTierCapacity = errors.New("no selected tier has capacity")

// errUnknownTier signals "explicit `@agent#tier` named a tier that does not
// exist, is disabled, or is not selected for this agent" (M-359). Callers
// block the trigger with tier_unavailable: no fallback, no queue.
var errUnknownTier = errors.New("unknown or unavailable tier")

// errNoExplicitTierCapacity signals "the explicit tier is cooling, offline or
// full" (M-359). Callers stamp the parked row and queue it anyway:
// tier_waiting_capacity is success-with-state, never a fallback.
var errNoExplicitTierCapacity = errors.New("explicit tier has no capacity")

// DefaultTierCooldown is how long a tier is skipped after its provider refused
// work with a capacity/rate-limit or quota failure (M-352). The daemon reports
// only the failure text — no Retry-After reaches the server — so the fail path
// arms this window; it is the same "short default" the Owner decision names.
const DefaultTierCooldown = 15 * time.Minute

// tierCooldownReasons are the failure reasons that mean "this provider is
// refusing right now" rather than "this task's work failed": a capacity/rate
// limit (429/529, overloaded) and an exhausted quota/billing window (402,
// usage limit). Both are already non-retryable, which is the same contract —
// do not retry on the same tier while it cools.
var tierCooldownReasons = map[string]bool{
	taskfailure.ReasonAgentProviderCapacityOrRateLimit.String(): true,
	taskfailure.ReasonAgentProviderQuotaLimit.String():          true,
	// M-634: a model that the runtime's authoritative catalog no longer
	// offers is a property of that tier member, not of the task. Cooling the
	// member lets the next resolve fall over to the next member/tier instead
	// of sending every run into the same "model not found in runtime catalog"
	// failure. Tier-less runs still arm nothing (see FailTask below).
	taskfailure.ReasonAgentModelNotFoundOrUnavailable.String(): true,
	// M-729: a usage-policy refusal is not a window that resets — the tier
	// does not become usable again after 15 minutes. Cooling the member lets
	// the next resolve fall over to a non-Freebuff tier; tierCooldownUntil
	// arms the long horizon below.
	taskfailure.ReasonPromptPolicyRefused.String(): true,
	// M-1079 (supersedes the M-853 short cooldown for runtime-down reasons):
	// runtime_offline / runtime_recovery / queued_expired are NOT in this
	// set and arm no cooldown on any tier. A down runtime is not a quota
	// window — the resolver already skips a non-claimable runtime at
	// resolve time, so a timed penalty only punished the tier after the
	// runtime recovered (and parked local tiers while a daemon flapped).
	// Failover loop-safety no longer needs the cooldown side-effect: the
	// M-1079 exclusion sets keep the failed member out of its own chain.
	// tierRuntimeDownReasons still drives failover eligibility and the
	// same-runtime retry suppression.
}

// tierIdleWatchdogWastedRun reports whether a failure is a wasted silent stop
// (M-887): the daemon's idle watchdog killed a run that had produced neither a
// tool call nor any output. That is the shape an upstream provider refusal
// takes over a transport that retries internally instead of failing the turn
// (OpenCode ACP hides `429` this way), so the tier layer treats it as a member
// refusal — arm the member cooldown and fail over. A watchdog stop *after*
// real output is a genuine hang and keeps the flat path.
func tierIdleWatchdogWastedRun(reason string, noToolCallsStarted bool, outputBytes int64) bool {
	if reason != taskfailure.ReasonIdleWatchdog.String() {
		return false
	}
	return noToolCallsStarted && outputBytes <= 0
}

// tierSlotID maps a task row (or trigger override) onto the pending slot
// the M-359 guard keys on: an explicit pick occupies its tier's slot, while
// plain triggers and auto-resolved rows share the NULL slot — so a plain
// `@agent` sees (and coalesces with) queued auto runs instead of
// double-enqueueing beside them.
func tierSlotID(tierID pgtype.UUID, explicit pgtype.Bool) pgtype.UUID {
	if explicit.Bool && explicit.Valid && tierID.Valid {
		return tierID
	}
	return pgtype.UUID{}
}

// tierCoolingDown reports whether a tier's provider is inside its cooldown
// window. A NULL or expired deadline is not cooling: the tier re-enters idx
// order by itself at the first resolve after cooldown_until.
func tierCoolingDown(until pgtype.Timestamptz, now time.Time) bool {
	return until.Valid && until.Time.After(now)
}

// M-497 (Owner Q4): roles are free workspace-defined keys. The three
// classic roles keep their quality bands; legacy names fold onto them during
// the transition. Custom keys pass through and resolve with no floor
// (requiredTierQuality returns 0 for unknown bands).
//
// M-888 re-based the bands on the live tier qualities (M-74 ADR, 7-14d data):
// the only auto-pickable architect tier measures 62 and the strongest
// auto-pickable engineer tier measures 60 once the paid tiers are manual-only,
// so the old floors ({72,75} architect, {50,65} engineer) made every architect
// run a quality fallback and capped engineer escalation at 60. The bands now
// span the qualities that actually exist: routine work starts at the cheap
// tier's quality, the hardest work demands the best measured tier. This is a
// deliberate, documented change — see the M-888 PR.
var tierQualityBands = map[string][2]int{
	"architect":  {55, 70},
	"management": {55, 70},
	"engineer":   {45, 62},
	// Legacy
	"leader":       {55, 70},
	"reviewer":     {55, 70},
	"orchestrator": {55, 70},
	"planning":     {55, 70},
}

// unratedTierQualityEnv overrides the quality assumed for a tier whose
// measured quality is NULL. M-888: an unrated tier is not a free pass at
// every floor — it is treated as a low default (45) so it can carry routine
// work but never wins a hard task. Operators can raise/lower the default
// without a code change; values outside 0..100 are ignored.
const unratedTierQualityEnv = "MULTICA_TIER_UNRATED_QUALITY"

// unratedTierQuality is the effective quality of a NULL-quality tier.
func unratedTierQuality() int {
	raw := strings.TrimSpace(os.Getenv(unratedTierQualityEnv))
	if raw == "" {
		return 45
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 || n > 100 {
		return 45
	}
	return n
}

// tierRoleKeyPattern constrains role keys to slug shape (mirrors the
// tier_role registry CHECK and handler validation).
var tierRoleKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func normalizeTierRole(r string) string {
	switch r {
	case "leader", "reviewer", "orchestrator":
		return "management"
	case "planning":
		return "architect"
	default:
		return r
	}
}

// tierAgentRole normalizes agent.Role; legacy roles map to the classic
// bands, custom workspace-defined keys pass through. Empty or malformed
// roles mean legacy unfiltered resolution.
func tierAgentRole(agent db.Agent) string {
	if !agent.Role.Valid {
		return ""
	}
	r := normalizeTierRole(agent.Role.String)
	if !tierRoleKeyPattern.MatchString(r) {
		return ""
	}
	return r
}

// difficultyFromProperties reads important_level (Scope, 1..5) and
// complexity (1..10) from the issue's Properties bag. Definition lookup is
// deterministic: active, workspace-scoped, number- or select-type defs named
// (case-insensitively) important_level / complexity; on duplicates the
// lowest property-UUID (lexicographic) wins. Select values resolve through
// the def's option list (option ID, then option name); legacy JSON numbers
// resolve on either def type; anything missing, invalid,
// fractional-non-integral, or out of range → 1.
func (s *TaskService) difficultyFromProperties(ctx context.Context, workspaceID pgtype.UUID, properties []byte) (important, complex int) {
	important, complex, _, _ = s.difficultyLevelsFromProperties(ctx, workspaceID, properties)
	return important, complex
}

// difficultyLevelsFromProperties is difficultyFromProperties plus the
// presence flags M-888 needs: a stored 1 is indistinguishable from an unset
// value in the plain form, and only an *unset* important_level may fall back
// to issue.priority.
func (s *TaskService) difficultyLevelsFromProperties(ctx context.Context, workspaceID pgtype.UUID, properties []byte) (important, complex int, importantSet, complexSet bool) {
	important, complex = 1, 1
	if len(properties) == 0 {
		return 1, 1, false, false
	}
	defs, err := s.Queries.ListIssueProperties(ctx, db.ListIssuePropertiesParams{
		WorkspaceID: workspaceID,
	})
	if err != nil {
		return 1, 1, false, false
	}
	wanted := map[string]db.IssueProperty{}
	for _, d := range defs {
		if d.ArchivedAt.Valid || (d.Type != "number" && d.Type != "select") {
			continue
		}
		switch key := lowerTierPropName(d.Name); key {
		case "important_level", "complexity":
			if prev, ok := wanted[key]; !ok || util.UUIDToString(d.ID) < util.UUIDToString(prev.ID) {
				wanted[key] = d
			}
		}
	}
	var bag map[string]json.RawMessage
	if err := json.Unmarshal(properties, &bag); err != nil {
		return 1, 1, false, false
	}
	if def, ok := wanted["important_level"]; ok {
		important, importantSet = difficultyLevelFromStored(bag[util.UUIDToString(def.ID)], def)
	}
	if def, ok := wanted["complexity"]; ok {
		complex, complexSet = difficultyLevelFromStored(bag[util.UUIDToString(def.ID)], def)
	}
	return important, complex, importantSet, complexSet
}

// difficultyFromIssue is the resolver's entry point (M-888): the explicit
// issue Properties win, and an unset important_level falls back to the
// issue's priority so every task carries a difficulty even when planning
// never ran (103 of 256 issues in the 14d sample had no properties).
// Complexity keeps its default of 1.
func (s *TaskService) difficultyFromIssue(ctx context.Context, workspaceID, issueID pgtype.UUID, properties []byte) (important, complex int) {
	important, complex, importantSet, _ := s.difficultyLevelsFromProperties(ctx, workspaceID, properties)
	if importantSet || !issueID.Valid {
		return important, complex
	}
	issue, err := s.Queries.GetIssue(ctx, issueID)
	if err != nil {
		return important, complex
	}
	return tierDifficultyFromPriority(issue.Priority), complex
}

// tierDifficultyFromPriority maps issue.priority to the default importance
// level (M-888): urgent 5, high 4, medium 2, low 1, none/unknown 1.
func tierDifficultyFromPriority(priority string) int {
	switch strings.ToLower(strings.TrimSpace(priority)) {
	case "urgent":
		return 5
	case "high":
		return 4
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 1
	}
}

// taskDifficulty is the scalar the min_difficulty gate compares (M-888): the
// harder of the two dimensions, 1..5. Complexity runs 1..10 (M-902) while
// min_difficulty is calibrated on 1..5, so complexity is folded down
// explicitly — complex5 = (complex+1)/2 — before the max: a Normal-5 task
// reads as difficulty 3 and never saturates a 4..5 high-quality gate, while
// an Extreme-10 still reads as 5. Averaging would let a (5,1) critical task
// look routine.
func taskDifficulty(important, complex int) int {
	complex5 := (clampDifficulty(complex, 10) + 1) / 2
	if important = clampDifficulty(important, 5); complex5 > important {
		return complex5
	}
	return important
}

// clampDifficulty pins a raw axis value into 1..max so out-of-range input
// can neither saturate a gate nor overshoot a band.
func clampDifficulty(v, max int) int {
	if v < 1 {
		return 1
	}
	if v > max {
		return max
	}
	return v
}

func lowerTierPropName(n string) string {
	return strings.ToLower(strings.TrimSpace(n))
}

// requiredTierQuality interpolates the role band by difficulty. Unknown or
// legacy (empty) role → 0: no floor, everything eligible. The two axes have
// different scales (Scope 1..5, Complexity 1..10), so each axis is
// normalized to [0,1] and blended evenly; (1,1) lands exactly on the band
// floor and (5,10) exactly on the ceiling, so Extreme-10 can demand the
// best measured tier without overshooting the band.
func requiredTierQuality(role string, important, complex int) int {
	band, ok := tierQualityBands[role]
	if !ok {
		return 0
	}
	lo, hi := band[0], band[1]
	blend := (float64(clampDifficulty(important, 5)-1)/4.0 + float64(clampDifficulty(complex, 10)-1)/9.0) / 2.0
	return lo + int(math.Ceil(float64(hi-lo)*blend))
}

// isWorkspaceOwner reports whether userID holds the owner role in workspace.
// Manual-only tiers are owner-only (admins excluded): the Owner's rule is
// "manually selected by owner only".
func (s *TaskService) isWorkspaceOwner(ctx context.Context, workspaceID, userID pgtype.UUID) bool {
	if !userID.Valid {
		return false
	}
	m, err := s.Queries.GetMemberByUserAndWorkspace(ctx, db.GetMemberByUserAndWorkspaceParams{
		UserID:      userID,
		WorkspaceID: workspaceID,
	})
	if err != nil {
		return false
	}
	return m.Role == "owner"
}

// resolveAgentTier picks the first usable tier for a use_tiers agent at
// enqueue (M-351, role/quality-aware in M-423). Candidates are the agent's
// selected tiers that are enabled AND role-matched, ordered by tier idx.
// Role match: agent with no role (legacy) keeps all selections; an agent
// with a role matches only tiers carrying that role — tiers with empty roles
// never match a role-set agent. Manual-only tiers never auto-resolve.
// Within survivors the required quality floor (role band + difficulty from
// the task issue's Properties, with priority as the unset-importance default
// since M-888) drops tiers below the floor. A NULL-quality tier is treated as
// the low default (45), not as a free pass. Tiers whose role row carries a
// min_difficulty above this task's difficulty are removed before the floor.
// The remaining set is ordered by cost ASC then role idx/creation (M-888),
// and an unknown stamp is flagged unverified. When no eligible tier has
// capacity, the resolver falls back to the highest known-quality available
// role-matched non-manual tier below the floor (deterministic idx/creation
// tie-break) and stamps fallback; if none is available it returns
// errNoTierCapacity and the caller queues. Cooling, online/freshness and slot
// checks (M-352/M-351) apply to every candidate including fallback, and the
// claim fence re-checks at dispatch.
// A use_tiers=false agent never reaches here and keeps the legacy
// agent.RuntimeID path untouched.
func (s *TaskService) resolveAgentTier(ctx context.Context, agent db.Agent) (tierResolution, error) {
	return s.resolveAgentTierForIssue(ctx, agent, pgtype.UUID{}, nil)
}

// resolveAgentTierForIssue is resolveAgentTier with the task issue attached
// so difficulty (important_level/complexity Properties) can raise the floor.
// Empty issueID or nil properties → levels default to 1.
func (s *TaskService) resolveAgentTierForIssue(ctx context.Context, agent db.Agent, issueID pgtype.UUID, properties []byte) (tierResolution, error) {
	return s.resolveAgentTierForIssueWithOverride(ctx, agent, issueID, properties, TierTriggerOverride{})
}

// resolveAgentTierForIssueWithOverride keeps the issue-resolver signature used
// by the rest of the service and its tests. M-1067 routes chat turns through
// resolveAgentTierForConversation with a chat session scope instead; both run
// the identical ladder and warm-first gate.
func (s *TaskService) resolveAgentTierForIssueWithOverride(ctx context.Context, agent db.Agent, issueID pgtype.UUID, properties []byte, override TierTriggerOverride) (tierResolution, error) {
	return s.resolveAgentTierForConversation(ctx, agent, tierConversationScope{issueID: issueID}, properties, override)
}

// resolveAgentTierForIssueWithOverride is resolveAgentTierForIssue with the
// trigger override carried for M-935 warm-session affinity (thread filter
// and failover opt-out). Explicit overrides never reach here — the caller
// branches before the auto path — so only ThreadCommentID/ThreadAuthorID
// and SkipWarmAffinity are read.
func (s *TaskService) resolveAgentTierUnpinned(ctx context.Context, agent db.Agent, scope tierConversationScope, properties []byte, override TierTriggerOverride) (tierResolution, error) {
	var none tierResolution
	issueID := scope.issueID
	role := tierAgentRole(agent)
	selections, err := s.Queries.ListAgentTiersForRole(ctx, db.ListAgentTiersForRoleParams{
		AgentID: agent.ID,
		Role:    role,
	})
	if err != nil {
		return none, err
	}
	roleConfig := s.tierRoleConfig(ctx, selections, role)
	enabled := make([]db.ModelTier, 0, len(selections))
	for _, sel := range selections {
		if !sel.Enabled || sel.ManualOnly {
			continue
		}
		if role == "" {
			if !sel.AutoPick {
				continue
			}
		} else if setting, ok := roleConfig[util.UUIDToString(sel.ID)]; !ok || !setting.autoPick {
			continue
		}
		enabled = append(enabled, sel)
	}
	if len(enabled) == 0 {
		return none, errNoTierCapacity
	}
	// M-497: order candidates by the role-specific idx for the agent's
	// role (then creation order). Tiers without a row for the role keep
	// their global idx — legacy tiers with no role match only legacy
	// agents, for whom no rows exist.
	idxOf := func(t db.ModelTier) int32 { return effectiveTierIdx(t, roleConfig) }
	sort.SliceStable(enabled, func(i, j int) bool {
		ii, jj := idxOf(enabled[i]), idxOf(enabled[j])
		if ii != jj {
			return ii < jj
		}
		return enabled[i].CreatedAt.Time.Before(enabled[j].CreatedAt.Time)
	})
	important, complex := 1, 1
	if issueID.Valid {
		important, complex = s.difficultyFromIssue(ctx, agent.WorkspaceID, issueID, properties)
	}
	required := requiredTierQuality(role, important, complex)
	difficulty := taskDifficulty(important, complex)
	minDiffOf := func(t db.ModelTier) int {
		if setting, ok := roleConfig[util.UUIDToString(t.ID)]; ok {
			return setting.minDifficulty
		}
		return 0
	}
	// M-888/M-1330: explicit 1..5 min_difficulty is a hard gate; Auto (0)
	// tiers failing their quality-derived floor are deferred, never dropped.
	// Cost ASC (idx tie-break) orders both sets; both steps run before the
	// quality floor so the fallback set cannot re-admit a hard-gated tier.
	empirical := s.tierEmpiricalLookup(ctx, agent.WorkspaceID)
	autoFloorOf := tierAutoFloorFunc(empirical)
	eligible, deferred := gateTiersByMinDifficulty(enabled, difficulty, minDiffOf, autoFloorOf)
	sortTiersByCostThenIdx(eligible, idxOf)
	sortTiersByCostThenIdx(deferred, idxOf)
	membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, concatTiers(eligible, deferred))
	// M-1079: failover exclusions remove failed members/tiers from every
	// path below (warm list, bound identity, fresh ladder, fallback).
	enabled, membersByTier = filterExcludedTierMembers(override, enabled, membersByTier)
	allowedTiers := tierSet(enabled)
	eligible = keepTiersInSet(eligible, allowedTiers)
	deferred = keepTiersInSet(deferred, allowedTiers)
	all := concatTiers(eligible, deferred)
	// M-959: re-rank by effective routing cost now that members (and their
	// open hour leases) are known; the pre-load sort above remains the
	// order members were batched in and the tie-break baseline.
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
	// M-1066: an open warm session is the conversation. It wins before the
	// cold bound identity and before the fresh cost ladder, and is not
	// evicted by the fresh quality floor or min_difficulty.
	if res, ok := s.warmFirstForConversation(ctx, agent, scope, override, enabled, membersByTier, runtimes); ok {
		return res, nil
	}
	// M-958: the sticky (issue, role/agent) identity wins over the cost
	// ladder while its bound tier stays healthy. An explicit pick never
	// reaches this auto path.
	// A cold bound tier must still be in the agent's selection; a tier
	// dropped from it is only reusable while its session is warm.
	memberOf := func(t db.ModelTier) bool {
		for _, sel := range selections {
			if util.UUIDToString(sel.ID) == util.UUIDToString(t.ID) {
				return true
			}
		}
		return false
	}
	// M-1190: a tier whose daemon can start the run beats one that would queue.
	if res, ok := s.preferFreeDaemon(ctx, runtimes, func(pool map[string]db.AgentRuntime, openOnly bool) (tierResolution, bool) {
		// The bound step may add its own runtime to the map it is given, so it
		// gets a copy and, in the free-daemon pass, its pick is checked.
		if res, ok := s.boundTierResolution(ctx, agent, issueID, override, all, membersByTier, maps.Clone(pool), required, now, difficulty, minDiffOf, memberOf); ok &&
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

type tierRoleConfig struct {
	idx           int32
	autoPick      bool
	minDifficulty int
}

// tierRoleConfig loads role order and auto-pick eligibility for candidate
// tiers. Legacy role-less agents continue using model_tier's global values.
func (s *TaskService) tierRoleConfig(ctx context.Context, tiers []db.ModelTier, role string) map[string]tierRoleConfig {
	out := map[string]tierRoleConfig{}
	canonical := normalizeTierRole(role)
	if canonical == "" || !tierRoleKeyPattern.MatchString(canonical) || s == nil || s.Queries == nil {
		return out
	}
	ids := make([]pgtype.UUID, 0, len(tiers))
	for _, t := range tiers {
		ids = append(ids, t.ID)
	}
	rows, err := s.Queries.ListModelTierRoleIdxForTiers(ctx, db.ListModelTierRoleIdxForTiersParams{
		Ids: ids, Role: canonical,
	})
	if err != nil {
		return out
	}
	for _, r := range rows {
		out[util.UUIDToString(r.TierID)] = tierRoleConfig{
			idx:           r.Idx,
			autoPick:      r.AutoPick,
			minDifficulty: int(r.MinDifficulty),
		}
	}
	return out
}

// effectiveTierIdx is the candidate order key: the role-specific idx when
// the tier has a row for the agent's role, else the global tier idx.
func effectiveTierIdx(t db.ModelTier, roleConfig map[string]tierRoleConfig) int32 {
	if setting, ok := roleConfig[util.UUIDToString(t.ID)]; ok {
		return setting.idx
	}
	return t.Idx
}

// gateTiersByMinDifficulty splits candidates by the difficulty gate (M-888,
// M-1330). An explicit 1..5 min_difficulty is a hard gate: tiers above this
// task's difficulty are dropped. Auto (0) is never a hard gate: a tier whose
// auto floor is above this task is deferred to the eligible pool, so the
// resolver tries it after the primary qualifying set instead of failing the
// resolve (e.g. an all-frontier list on a routine task).
func gateTiersByMinDifficulty(tiers []db.ModelTier, difficulty int, minDiffOf func(db.ModelTier) int, autoFloorOf func(db.ModelTier) int) (eligible, deferred []db.ModelTier) {
	eligible = make([]db.ModelTier, 0, len(tiers))
	deferred = make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		min := minDiffOf(t)
		if min > 0 {
			if difficulty < min {
				continue
			}
			eligible = append(eligible, t)
			continue
		}
		if autoFloorOf != nil && difficulty < autoFloorOf(t) {
			deferred = append(deferred, t)
			continue
		}
		eligible = append(eligible, t)
	}
	return eligible, deferred
}

// concatTiers returns eligible followed by deferred as one slice without
// aliasing the inputs.
func concatTiers(eligible, deferred []db.ModelTier) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(eligible)+len(deferred))
	out = append(out, eligible...)
	out = append(out, deferred...)
	return out
}

// keepTiersInSet filters tiers to those present in allowed.
func keepTiersInSet(tiers []db.ModelTier, allowed map[string]struct{}) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		if _, ok := allowed[util.UUIDToString(t.ID)]; ok {
			out = append(out, t)
		}
	}
	return out
}

func tierSet(tiers []db.ModelTier) map[string]struct{} {
	out := make(map[string]struct{}, len(tiers))
	for _, t := range tiers {
		out[util.UUIDToString(t.ID)] = struct{}{}
	}
	return out
}

// sortTiersByCostThenIdx orders qualifying candidates by cost ascending,
// then role idx, then creation order (M-888). A tier with no stored cost is
// unknown, not free: it sorts after every measured cost so the tie-break can
// never turn "cost not configured" into "cheapest".
func sortTiersByCostThenIdx(tiers []db.ModelTier, idxOf func(db.ModelTier) int32) {
	sort.SliceStable(tiers, func(i, j int) bool {
		ci, cj := tierCostValue(tiers[i]), tierCostValue(tiers[j])
		if ci != cj {
			return ci < cj
		}
		ii, jj := idxOf(tiers[i]), idxOf(tiers[j])
		if ii != jj {
			return ii < jj
		}
		return tiers[i].CreatedAt.Time.Before(tiers[j].CreatedAt.Time)
	})
}

// tierCostValue maps model_tier.cost onto a sortable float. NULL (unknown)
// sorts last via +Inf.
func tierCostValue(t db.ModelTier) float64 {
	if !t.Cost.Valid {
		return math.Inf(1)
	}
	f, err := t.Cost.Float64Value()
	if err != nil || !f.Valid {
		return math.Inf(1)
	}
	return f.Float64
}

// sortTiersByEffectiveCost orders candidates by their M-959 effective
// routing cost (see EffectiveRoutingCost) instead of the bare stored cost:
// an hour_quota tier inside its paid hour routes at 0 and therefore beats a
// cold tier of equal quality, while a cold hour_quota tier routes at its
// credit cost so a cheaper tier wins before a new paid hour is opened.
// Ties keep the M-888 order (role idx, then creation).
func sortTiersByEffectiveCost(tiers []db.ModelTier, idxOf func(db.ModelTier) int32, costOf func(db.ModelTier) float64) {
	sort.SliceStable(tiers, func(i, j int) bool {
		ci, cj := costOf(tiers[i]), costOf(tiers[j])
		if ci != cj {
			return ci < cj
		}
		ii, jj := idxOf(tiers[i]), idxOf(tiers[j])
		if ii != jj {
			return ii < jj
		}
		return tiers[i].CreatedAt.Time.Before(tiers[j].CreatedAt.Time)
	})
}

// effectiveCostOf builds the costOf for sortTiersByEffectiveCost: each
// tier's stored cost (or +Inf when unknown) adjusted by its cost regime.
// Hour-quota leases are looked up once per tier (first enabled member —
// the member the resolver would try first); any lookup failure reads as
// "no open lease" (cold), which is the safe direction: it never invents a
// sunk window.
func (s *TaskService) hourQuotaLeaseMap(ctx context.Context, tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember) map[string]*LeaseStats {
	out := map[string]*LeaseStats{}
	if s == nil || s.Queries == nil {
		return out
	}
	for _, t := range tiers {
		if CostModelFromTier(t.CostModel) != CostModelHourQuota {
			continue
		}
		key := util.UUIDToString(t.ID)
		out[key] = s.openHourQuotaLease(ctx, t, membersByTier[key])
	}
	return out
}

func (s *TaskService) effectiveCostOfWithLeases(leases map[string]*LeaseStats) func(db.ModelTier) float64 {
	return func(t db.ModelTier) float64 {
		known := t.Cost.Valid
		var stored float64
		if known {
			stored = tierCostValue(t)
			known = !math.IsInf(stored, 1)
		}
		var lease *LeaseStats
		if CostModelFromTier(t.CostModel) == CostModelHourQuota {
			lease = leases[util.UUIDToString(t.ID)]
		}
		return EffectiveRoutingCost(stored, known, t.CostModel, t.CostConfig, lease)
	}
}

func (s *TaskService) effectiveCostOf(ctx context.Context, membersByTier map[string][]db.ModelTierMember) func(db.ModelTier) float64 {
	leaseCache := map[string]*LeaseStats{}
	return func(t db.ModelTier) float64 {
		known := t.Cost.Valid
		var stored float64
		if known {
			stored = tierCostValue(t)
			known = !math.IsInf(stored, 1)
		}
		var lease *LeaseStats
		if CostModelFromTier(t.CostModel) == CostModelHourQuota && s != nil && s.Queries != nil {
			key := util.UUIDToString(t.ID)
			if cached, ok := leaseCache[key]; ok {
				lease = cached
			} else {
				lease = s.openHourQuotaLease(ctx, t, membersByTier[key])
				leaseCache[key] = lease
			}
		}
		return EffectiveRoutingCost(stored, known, t.CostModel, t.CostConfig, lease)
	}
}

// openHourQuotaLease returns the open lease stats for the tier's enabled
// member/model that has an active paid window (the one with the most time
// remaining when several do), or nil when none is open (or the tier is
// legacy/memberless). M-1015: every enabled member is checked, not only
// members[0], so a lease opened on a non-first member still counts as sunk
// for the tier.
func (s *TaskService) openHourQuotaLease(ctx context.Context, t db.ModelTier, members []db.ModelTierMember) *LeaseStats {
	if len(members) == 0 || s == nil || s.Queries == nil {
		return nil
	}
	var best *LeaseStats
	for _, m := range members {
		if !m.Enabled {
			continue
		}
		model := m.Model
		if model == "" {
			model = t.Model
		}
		row, err := s.Queries.OpenTierSessionLease(ctx, db.OpenTierSessionLeaseParams{
			TierMemberID: m.ID,
			Model:        model,
		})
		if err != nil || !row.ExpiresAt.Valid {
			continue
		}
		credit := 0.0
		if row.CreditCostUsd.Valid {
			if f, ferr := row.CreditCostUsd.Float64Value(); ferr == nil && f.Valid {
				credit = f.Float64
			}
		}
		window := int64(row.ExpiresAt.Time.Sub(row.StartedAt.Time).Minutes())
		lease := LeaseFromRow(row.StartedAt.Time, row.ExpiresAt.Time, int64(row.TaskCount), int64(row.ActiveSeconds), credit, window)
		if lease.Active && (best == nil || lease.RemainingSec > best.RemainingSec) {
			best = lease
		}
	}
	return best
}

// tierMemberAvailability is one role-matched candidate tier+member with its
// runtime resolved for the capacity check (M-481).
type tierMemberAvailability struct {
	tier    db.ModelTier
	member  db.ModelTierMember
	runtime db.AgentRuntime
	legacy  bool // true when falling back to tier-level fields (no members)
}

// tierAvailability is kept for legacy/test compatibility.
type tierAvailability struct {
	tier    db.ModelTier
	runtime db.AgentRuntime
}

func tierResolutionForMember(av tierMemberAvailability, fallback, unverified bool) tierResolution {
	model := av.member.Model
	thinking := av.member.ThinkingLevel
	if av.legacy {
		model = av.tier.Model
		thinking = av.tier.ThinkingLevel
	}
	return tierResolution{
		runtimeID:         av.runtime.ID,
		modelOverride:     pgtype.Text{String: model, Valid: model != ""},
		thinkingLevel:     tierTextOrNull(thinking),
		serviceTier:       tierTextOrNull(av.tier.ServiceTier),
		tierID:            av.tier.ID,
		memberID:          av.member.ID,
		hasCapacity:       true,
		qualityFallback:   fallback,
		qualityUnverified: unverified,
	}
}

// tierResolutionFor builds the enqueue stamp from a legacy tier-level pick.
func tierResolutionFor(av tierAvailability, fallback, unverified bool) tierResolution {
	return tierResolution{
		runtimeID:         av.runtime.ID,
		modelOverride:     pgtype.Text{String: av.tier.Model, Valid: av.tier.Model != ""},
		thinkingLevel:     tierTextOrNull(av.tier.ThinkingLevel),
		serviceTier:       tierTextOrNull(av.tier.ServiceTier),
		tierID:            av.tier.ID,
		hasCapacity:       true,
		qualityFallback:   fallback,
		qualityUnverified: unverified,
	}
}

// qualifyingTiers keeps every role-matched tier the floor admits — measured
// at or above it, plus NULL-quality tiers whose assumed default clears it —
// in the input's cost/idx/creation order. M-888: a NULL quality is no longer
// admitted at every floor; it counts as unratedTierQuality() (default 45), so
// an unrated tier can carry routine work but never a hard task. The caller
// stamps unverified per chosen tier.
func qualifyingTiers(tiers []db.ModelTier, required int) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		if required > 0 && tierEffectiveQuality(t) < required {
			continue
		}
		out = append(out, t)
	}
	return out
}

// tierEffectiveQuality is the quality the floor compares: the measured value
// when present, else the configurable low default for unrated tiers (M-888).
func tierEffectiveQuality(t db.ModelTier) int {
	if t.Quality.Valid {
		return int(t.Quality.Int32)
	}
	return unratedTierQuality()
}

// splitTiersByFloor partitions role-matched tiers at the required floor:
// eligible (measured quality >= floor, idx order kept), unknown (NULL
// quality), below (measured < floor, for fallback ranking). Tiers arrive in
// idx/creation order from ListAgentTiersForRole and each partition keeps it.
func splitTiersByFloor(tiers []db.ModelTier, required int) (eligible, unknown, below []db.ModelTier) {
	for _, t := range tiers {
		if !t.Quality.Valid {
			unknown = append(unknown, t)
			continue
		}
		if required > 0 && int(t.Quality.Int32) < required {
			below = append(below, t)
			continue
		}
		eligible = append(eligible, t)
	}
	return eligible, unknown, below
}

// batchTierRuntimes fetches the distinct runtimes behind candidate tiers once.
func (s *TaskService) batchTierMembersAndRuntimes(ctx context.Context, tiers []db.ModelTier) (map[string][]db.ModelTierMember, map[string]db.AgentRuntime) {
	membersByTier := map[string][]db.ModelTierMember{}
	runtimeIDs := map[string]pgtype.UUID{}
	for _, t := range tiers {
		tid := util.UUIDToString(t.ID)
		members, err := s.Queries.ListEnabledModelTierMembersByTier(ctx, t.ID)
		if err == nil && len(members) > 0 {
			membersByTier[tid] = members
			for _, m := range members {
				if m.RuntimeID.Valid {
					runtimeIDs[util.UUIDToString(m.RuntimeID)] = m.RuntimeID
				}
			}
			continue
		}
		// Legacy fallback: tier with no members behaves like pre-M481 tier.
		if t.RuntimeID.Valid {
			runtimeIDs[util.UUIDToString(t.RuntimeID)] = t.RuntimeID
		}
	}
	// S2 (M-1135): overlay the machine-wide quota cooldown shared across the
	// owner's workspaces before any capacity check reads these rows.
	s.applyMachineCooldownsMMX(ctx, tiers, membersByTier)
	runtimes := map[string]db.AgentRuntime{}
	if len(runtimeIDs) == 0 {
		return membersByTier, runtimes
	}
	ids := make([]pgtype.UUID, 0, len(runtimeIDs))
	for _, id := range runtimeIDs {
		ids = append(ids, id)
	}
	rows, err := s.Queries.GetAgentRuntimes(ctx, ids)
	if err == nil {
		for _, rt := range rows {
			runtimes[util.UUIDToString(rt.ID)] = rt
		}
	}
	return membersByTier, runtimes
}

func firstTierMemberWithCapacity(ctx context.Context, flags *featureflag.Service, q *db.Queries, tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember, runtimes map[string]db.AgentRuntime, now time.Time) (tierMemberAvailability, bool) {
	for _, t := range tiers {
		if av, ok := tierMemberCapacity(ctx, flags, q, t, membersByTier, runtimes, now); ok {
			return av, true
		}
	}
	return tierMemberAvailability{}, false
}

func tierMemberCapacity(ctx context.Context, flags *featureflag.Service, q *db.Queries, t db.ModelTier, membersByTier map[string][]db.ModelTierMember, runtimes map[string]db.AgentRuntime, now time.Time) (tierMemberAvailability, bool) {
	members := membersByTier[util.UUIDToString(t.ID)]
	if len(members) == 0 {
		// Legacy tier without members: use tier-level fields.
		if av, ok := tierCapacity(ctx, flags, q, t, runtimes, now); ok {
			return tierMemberAvailability{tier: av.tier, runtime: av.runtime, legacy: true}, true
		}
		return tierMemberAvailability{}, false
	}
	for _, m := range members {
		if av, ok := memberCapacity(ctx, flags, q, t, m, runtimes, now); ok {
			return av, true
		}
	}
	return tierMemberAvailability{}, false
}

func memberCapacity(ctx context.Context, flags *featureflag.Service, q *db.Queries, t db.ModelTier, m db.ModelTierMember, runtimes map[string]db.AgentRuntime, now time.Time) (tierMemberAvailability, bool) {
	if !m.Enabled {
		return tierMemberAvailability{}, false
	}
	if tierCoolingDown(m.CooldownUntil, now) || tierCoolingDown(t.CooldownUntil, now) {
		return tierMemberAvailability{}, false
	}
	if !m.RuntimeID.Valid {
		return tierMemberAvailability{}, false
	}
	rt, ok := runtimes[util.UUIDToString(m.RuntimeID)]
	if !ok || !isRuntimeClaimable(rt) {
		return tierMemberAvailability{}, false
	}
	// M-887: the member's own quota and the runtime's host cap are both
	// honoured through the shared formula; a runtime at cap is no free slot
	// even when this member has never run.
	// M-1331: for a single-slot hour_quota runtime (e.g. Freebuff 0ca44a4e),
	// check live occupancy across ALL agents and tiers bound to rt.
	free, err := MemberFreeSlots(ctx, flags, q, m, hourQuotaAdjustedRuntime(t.CostModel, m.ProviderSlots, rt))
	if err != nil || free <= 0 {
		return tierMemberAvailability{}, false
	}
	return tierMemberAvailability{tier: t, member: m, runtime: rt}, true
}

func tierCapacity(ctx context.Context, flags *featureflag.Service, q *db.Queries, t db.ModelTier, runtimes map[string]db.AgentRuntime, now time.Time) (tierAvailability, bool) {
	if tierCoolingDown(t.CooldownUntil, now) {
		return tierAvailability{}, false
	}
	rt, ok := runtimes[util.UUIDToString(t.RuntimeID)]
	if !t.RuntimeID.Valid || !ok {
		return tierAvailability{}, false
	}
	if !isRuntimeClaimable(rt) {
		return tierAvailability{}, false
	}
	free, err := LegacyTierFreeSlots(ctx, flags, q, t, hourQuotaAdjustedRuntime(t.CostModel, t.ProviderSlots, rt))
	if err != nil || free <= 0 {
		return tierAvailability{}, false
	}
	return tierAvailability{tier: t, runtime: rt}, true
}

func (s *TaskService) batchTierRuntimes(ctx context.Context, tiers []db.ModelTier) map[string]db.AgentRuntime {
	_, runtimes := s.batchTierMembersAndRuntimes(ctx, tiers)
	return runtimes
}

func firstTierWithCapacity(ctx context.Context, flags *featureflag.Service, q *db.Queries, tiers []db.ModelTier, runtimes map[string]db.AgentRuntime, now time.Time) (tierAvailability, bool) {
	for _, t := range tiers {
		if av, ok := tierCapacity(ctx, flags, q, t, runtimes, now); ok {
			return av, true
		}
	}
	return tierAvailability{}, false
}

func fallbackTierMember(ctx context.Context, flags *featureflag.Service, q *db.Queries, tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember, runtimes map[string]db.AgentRuntime, required int, now time.Time, idxOf func(db.ModelTier) int32, costOf func(db.ModelTier) float64) (tierMemberAvailability, bool) {
	// M-914: a busy/cooling measured set must not strand free unrated tiers.
	// Unknown (quality NULL) tiers are never eligible at or above the floor,
	// so they only run here — measured tiers below the floor first (highest
	// quality wins), then unrated tiers in role idx order. The caller gated
	// min_difficulty before this, so the fallback cannot re-admit a tier the
	// operator gated out.
	// M-1066: within both groups a sunk open hour_quota lease (effective
	// cost 0) outranks quality/idx order — the hour is already paid for.
	sunk := func(t db.ModelTier) bool {
		return costOf != nil && CostModelFromTier(t.CostModel) == CostModelHourQuota && costOf(t) == 0
	}
	_, unknown, below := splitTiersByFloor(tiers, required)
	ordered := append([]db.ModelTier(nil), below...)
	sortTiersByQualityDescWithIdx(ordered, idxOf)
	for _, t := range sunkFirst(ordered, sunk) {
		if t.ManualOnly {
			continue
		}
		if av, ok := tierMemberCapacity(ctx, flags, q, t, membersByTier, runtimes, now); ok {
			return av, true
		}
	}
	if len(unknown) > 0 {
		byIdx := append([]db.ModelTier(nil), unknown...)
		sort.SliceStable(byIdx, func(i, j int) bool {
			ii, jj := idxOf(byIdx[i]), idxOf(byIdx[j])
			if ii != jj {
				return ii < jj
			}
			return byIdx[i].CreatedAt.Time.Before(byIdx[j].CreatedAt.Time)
		})
		for _, t := range sunkFirst(byIdx, sunk) {
			if t.ManualOnly {
				continue
			}
			if av, ok := tierMemberCapacity(ctx, flags, q, t, membersByTier, runtimes, now); ok {
				return av, true
			}
		}
	}
	return tierMemberAvailability{}, false
}

// sunkFirst stably partitions fallback candidates so tiers with an open
// sunk lease are tried before the rest, preserving each group's own order.
func sunkFirst(tiers []db.ModelTier, sunk func(db.ModelTier) bool) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		if sunk(t) {
			out = append(out, t)
		}
	}
	for _, t := range tiers {
		if !sunk(t) {
			out = append(out, t)
		}
	}
	return out
}

func fallbackTier(ctx context.Context, flags *featureflag.Service, q *db.Queries, tiers []db.ModelTier, runtimes map[string]db.AgentRuntime, required int, now time.Time) (tierAvailability, bool) {
	// M-914: same unknown-after-below order as fallbackTierMember, for the
	// legacy tier-level path (tiers without members).
	_, unknown, below := splitTiersByFloor(tiers, required)
	ordered := append([]db.ModelTier(nil), below...)
	sortTiersByQualityDesc(ordered)
	for _, t := range ordered {
		if t.ManualOnly {
			continue
		}
		if av, ok := tierCapacity(ctx, flags, q, t, runtimes, now); ok {
			return av, true
		}
	}
	if len(unknown) > 0 {
		byIdx := append([]db.ModelTier(nil), unknown...)
		sort.SliceStable(byIdx, func(i, j int) bool {
			if byIdx[i].Idx != byIdx[j].Idx {
				return byIdx[i].Idx < byIdx[j].Idx
			}
			return byIdx[i].CreatedAt.Time.Before(byIdx[j].CreatedAt.Time)
		})
		for _, t := range byIdx {
			if t.ManualOnly {
				continue
			}
			if av, ok := tierCapacity(ctx, flags, q, t, runtimes, now); ok {
				return av, true
			}
		}
	}
	return tierAvailability{}, false
}

// sortTiersByQualityDesc orders measured tiers quality-desc, idx-asc,
// created_at-asc. Callers only pass measured tiers (no NULL quality).
func sortTiersByQualityDesc(tiers []db.ModelTier) {
	sortTiersByQualityDescWithIdx(tiers, func(t db.ModelTier) int32 { return t.Idx })
}

// sortTiersByQualityDescWithIdx is sortTiersByQualityDesc with a pluggable
// order key (M-497): the resolver passes the role-specific idx so the
// fallback tie-break follows the agent's role list, not the global order.
func sortTiersByQualityDescWithIdx(tiers []db.ModelTier, idxOf func(db.ModelTier) int32) {
	sort.SliceStable(tiers, func(i, j int) bool {
		qi, qj := tiers[i].Quality.Int32, tiers[j].Quality.Int32
		if qi != qj {
			return qi > qj
		}
		ii, jj := idxOf(tiers[i]), idxOf(tiers[j])
		if ii != jj {
			return ii < jj
		}
		return tiers[i].CreatedAt.Time.Before(tiers[j].CreatedAt.Time)
	})
}

// isRuntimeClaimable mirrors the online/freshness half of the ClaimAgentTask
// fence: status online and a heartbeat within RuntimeClaimFreshnessSeconds.
// Owner/visibility checks stay in the claim path; enqueue only avoids
// stamping a row that no daemon could pick up yet.
func isRuntimeClaimable(rt db.AgentRuntime) bool {
	if rt.Status != "online" {
		return false
	}
	lastSeen := rt.UpdatedAt.Time
	if rt.LastSeenAt.Valid {
		lastSeen = rt.LastSeenAt.Time
	}
	if lastSeen.IsZero() {
		return false
	}
	return time.Since(lastSeen).Seconds() <= RuntimeClaimFreshnessSeconds
}

// tierTextOrNull maps a nullable tier text column onto pgtype.Text.
func tierTextOrNull(v pgtype.Text) pgtype.Text {
	if !v.Valid || v.String == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: v.String, Valid: true}
}

// resolveExplicitTier stamps one named tier for an `@agent#tier` trigger
// (M-359, owner-gated in M-423). The tier must exist in the agent's
// workspace, be enabled, and — when the agent uses tiers — be among the
// agent's selections. Manual-only tiers additionally require the requester
// to be a workspace owner; anyone else gets errUnknownTier (blocked, no
// fallback, no information leak). A use_tiers=false agent may name any
// enabled workspace tier: the pick overrides the single runtime for that run.
// Missing/disabled/unselected/non-owner-manual → errUnknownTier (blocked).
// Cooling, offline or full → errNoExplicitTierCapacity (parked, no fallback).
func (s *TaskService) resolveExplicitTier(ctx context.Context, agent db.Agent, workspaceID pgtype.UUID, tierName string) (tierResolution, error) {
	return s.resolveExplicitTierAs(ctx, agent, workspaceID, tierName, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}, true)
}

// resolveExplicitTierAs is resolveExplicitTier with the triggering
// requester's user id for the manual-only owner check. Callers that know who
// triggered (comment mentions, assign writes, chat tier picks, quick-create)
// MUST pass it; an invalid (unknown) requester never satisfies manual-only.
// issueID/triggerCommentID/skipWarm drive warm-member preference in the
// stamp (M-1009); invalid issue or skipWarm=true keeps position-order.
func (s *TaskService) resolveExplicitTierAs(ctx context.Context, agent db.Agent, workspaceID pgtype.UUID, tierName string, requester pgtype.UUID, issueID, triggerCommentID pgtype.UUID, skipWarm bool) (tierResolution, error) {
	var none tierResolution
	tier, err := s.LookupExplicitTierAs(ctx, agent, workspaceID, tierName, requester)
	if err != nil {
		return none, err
	}
	return s.stampExplicitTierWarm(ctx, agent, tier, issueID, triggerCommentID, skipWarm)
}

// resolveExplicitTierByID is resolveExplicitTier for an already-validated
// tier UUID (tier picker, API override). Same semantics: unknown/disabled/
// unselected/non-owner-manual → errUnknownTier, cooling/offline/full →
// errNoExplicitTierCapacity.
func (s *TaskService) resolveExplicitTierByID(ctx context.Context, agent db.Agent, tierID pgtype.UUID) (tierResolution, error) {
	return s.resolveExplicitTierByIDAs(ctx, agent, tierID, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}, true)
}

// resolveExplicitTierByIDAs is resolveExplicitTierByID with the triggering
// requester's user id for the manual-only owner check. The parked-explicit
// restamp path passes the task's stored originator (trusted at restamp: the
// stamp was owner-authorized at enqueue, and membership is re-checked below);
// any other invalid requester fails manual-only tiers.
func (s *TaskService) resolveExplicitTierByIDAs(ctx context.Context, agent db.Agent, tierID pgtype.UUID, requester pgtype.UUID, issueID, triggerCommentID pgtype.UUID, skipWarm bool) (tierResolution, error) {
	var none tierResolution
	tier, err := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
		ID:          tierID,
		WorkspaceID: agent.WorkspaceID,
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
	if tier.ManualOnly && !s.isWorkspaceOwner(ctx, agent.WorkspaceID, requester) {
		return none, errUnknownTier
	}
	if agent.UseTiers {
		return s.resolveExplicitTierAs(ctx, agent, agent.WorkspaceID, tier.Name, requester, issueID, triggerCommentID, skipWarm)
	}
	return s.stampExplicitTierWarm(ctx, agent, tier, issueID, triggerCommentID, skipWarm)
}

// LookupExplicitTier validates one named tier for an explicit pick (M-359)
// and returns its row: the tier must exist in the workspace, be enabled, and
// — for a use_tiers agent — be among the agent's selections. Anything else is
// errUnknownTier (blocked, no fallback). Case-insensitive exact match: the
// (workspace_id, lower(name)) unique index admits at most one row.
// Manual-only tiers are validated here too: the unknown-requester form never
// satisfies them (use LookupExplicitTierAs with the requester instead).
func (s *TaskService) LookupExplicitTier(ctx context.Context, agent db.Agent, workspaceID pgtype.UUID, tierName string) (db.ModelTier, error) {
	return s.LookupExplicitTierAs(ctx, agent, workspaceID, tierName, pgtype.UUID{})
}

// LookupExplicitTierAs is LookupExplicitTier with the triggering requester's
// user id. Manual-only tiers require a workspace owner requester; every other
// validation is identical. Role mismatch is NOT checked on the explicit path:
// the pick narrows to a named tier (M-359) and the owner/assignee chose it
// deliberately, so role filtering applies to auto-resolve only.
func (s *TaskService) LookupExplicitTierAs(ctx context.Context, agent db.Agent, workspaceID pgtype.UUID, tierName string, requester pgtype.UUID) (db.ModelTier, error) {
	var none db.ModelTier
	tier, err := s.Queries.GetModelTierByNameInWorkspace(ctx, db.GetModelTierByNameInWorkspaceParams{
		WorkspaceID: workspaceID,
		Lower:       tierName,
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
	if tier.ManualOnly && !s.isWorkspaceOwner(ctx, workspaceID, requester) {
		return none, errUnknownTier
	}
	if agent.UseTiers {
		// M-510/M-589: a Role is tier-mode, but its tier list is the role-keyed
		// M-497 index and never agent_tier — a Role has no selections of its
		// own to consult. Validate it exactly as the enqueue path validates a
		// forced pick by id (roleExplicitTier), so `@Role#tier` and the tier
		// picker agree on which names a Role may name.
		if roleRunEnabled(ctx, s, agent) {
			if _, rerr := s.roleExplicitTier(ctx, agent, normalizeTierRole(agent.TierRole.String), tier.ID, requester); rerr != nil {
				return none, rerr
			}
			return tier, nil
		}
		selected, err := s.Queries.ListAgentTierIDs(ctx, agent.ID)
		if err != nil {
			return none, err
		}
		for _, id := range selected {
			if util.UUIDToString(id) == util.UUIDToString(tier.ID) {
				return tier, nil
			}
		}
		return none, errUnknownTier
	}
	return tier, nil
}

// stampExplicitTier stamps one validated tier without warm preference.
// Callers with issue context use stampExplicitTierWarm instead.
func (s *TaskService) stampExplicitTier(ctx context.Context, tier db.ModelTier) (tierResolution, error) {
	return s.stampExplicitTierWarm(ctx, db.Agent{}, tier, pgtype.UUID{}, pgtype.UUID{}, true)
}

// stampExplicitTierWarm applies member traversal to one validated tier
// profile (M-481). When warm affinity is not skipped and an issue is in
// scope, the tier's warm member wins first (isWarmResume set, the
// resume_concurrency burst honored) because the tier was already chosen
// explicitly — affinity only picks the member inside it, so a manual-only
// tier the caller authorized may refine. A warm member that is busy
// beyond even its warm slots falls back to the position-order scan below:
// the warm preference changes WHICH member is picked, never whether the
// explicit pick parks. First available member in position order wins;
// if all members are unavailable the explicit pick parks
// (errNoExplicitTierCapacity), no fallback.
func (s *TaskService) stampExplicitTierWarm(ctx context.Context, agent db.Agent, tier db.ModelTier, issueID, triggerCommentID pgtype.UUID, skipWarm bool) (tierResolution, error) {
	var none tierResolution
	if !skipWarm && issueID.Valid && tier.Enabled {
		membersByTier, runtimes := s.batchTierMembersAndRuntimes(ctx, []db.ModelTier{tier})
		if res, ok := s.warmMemberInTier(ctx, agent, tier, membersByTier, runtimes, issueID, triggerCommentID); ok {
			return res, nil
		}
	}
	members, err := s.Queries.ListEnabledModelTierMembersByTier(ctx, tier.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	s.overlayMachineCooldownForTierMMX(ctx, &tier, members)
	now := time.Now()
	if len(members) == 0 {
		// Legacy tier without members.
		if tierCoolingDown(tier.CooldownUntil, now) || !tier.RuntimeID.Valid {
			return none, errNoExplicitTierCapacity
		}
		rt, rerr := s.Queries.GetAgentRuntime(ctx, tier.RuntimeID)
		if rerr != nil || !isRuntimeClaimable(rt) {
			return none, errNoExplicitTierCapacity
		}
		free, cerr := LegacyTierFreeSlots(ctx, s.FeatureFlags, s.Queries, tier, hourQuotaAdjustedRuntime(tier.CostModel, tier.ProviderSlots, rt))
		if cerr != nil {
			return none, cerr
		}
		if free <= 0 {
			return none, errNoExplicitTierCapacity
		}
		return tierResolution{
			runtimeID:         rt.ID,
			modelOverride:     pgtype.Text{String: tier.Model, Valid: tier.Model != ""},
			thinkingLevel:     tierTextOrNull(tier.ThinkingLevel),
			serviceTier:       tierTextOrNull(tier.ServiceTier),
			tierID:            tier.ID,
			hasCapacity:       true,
			qualityUnverified: !tier.Quality.Valid,
		}, nil
	}
	for _, m := range members {
		if tierCoolingDown(m.CooldownUntil, now) || !m.RuntimeID.Valid {
			continue
		}
		rt, rerr := s.Queries.GetAgentRuntime(ctx, m.RuntimeID)
		if rerr != nil || !isRuntimeClaimable(rt) {
			continue
		}
		free, cerr := MemberFreeSlots(ctx, s.FeatureFlags, s.Queries, m, hourQuotaAdjustedRuntime(tier.CostModel, m.ProviderSlots, rt))
		if cerr != nil {
			return none, cerr
		}
		if free <= 0 {
			continue
		}
		return tierResolution{
			runtimeID:         rt.ID,
			modelOverride:     pgtype.Text{String: m.Model, Valid: m.Model != ""},
			thinkingLevel:     tierTextOrNull(m.ThinkingLevel),
			serviceTier:       tierTextOrNull(tier.ServiceTier),
			tierID:            tier.ID,
			memberID:          m.ID,
			hasCapacity:       true,
			qualityUnverified: !tier.Quality.Valid,
		}, nil
	}
	return none, errNoExplicitTierCapacity
}
