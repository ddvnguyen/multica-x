package service

// M-935: warm-session affinity in the auto-tier resolver.
//
// Back-to-back turns on one (agent, issue) kept changing tier (58 of 314
// sampled runs switched tier after a *completed* run) because the resolver
// picks cheapest-first and never looks at the session. A switch drops the
// provider cache the claim would otherwise resume (the claim gates a resume
// on prior.RuntimeID == task.RuntimeID), so every switch pays a full
// re-read and burns tokens.
//
// Before the cost ladder, the resolver now tries the member that already
// holds this conversation's session: the member of the run in flight, else
// the member behind the newest resumable session (GetLastTaskSession). The
// candidate wins only when the daemon would actually resume it — same
// warmth table the claim enforces (policy not always_new, idle within the
// resume window, context under the ceiling, same model) — and only when it
// is healthy (auto-eligible, passes the difficulty/quality floor, enabled,
// not cooling, runtime online, free slot). Otherwise the ladder runs
// unchanged. A busy warm member never parks the task: the ladder (or the
// park path) decides.
//
// The auto ladder never uses affinity on manual-only tiers or failover
// replacements (SkipWarmAffinity, plus any task whose context carries a
// failover chain), nor on a warm source whose last failure was a tier
// reason (quota, capacity, runtime down — the ladder must move on).
// Explicit #tier / preset / runtime overrides return before the auto
// path; a caller that has already authorized a tier (an explicit pick, an
// owner-gated thread preference) may still refine that tier to its warm
// member by passing allowManualOnly=true — affinity inside an already
// chosen tier, never a tier selection of its own.
//
// Restamp (parked-row promotion) and the stale-move sweep share the resolve
// functions, so they inherit affinity automatically — except parked
// failover replacements, which keep SkipWarmAffinity via their context.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/sessionpolicy"
)

// warmAffinityTierFailure reports whether failureReason is about the tier
// rather than the work: quota/capacity/rate-limit, model-not-found, policy
// refusal, or a runtime-down reason. After such a failure the next run must
// move on through the ladder (the failed member is usually cooling
// anyway); sticking to it would fight the failover.
func warmAffinityTierFailure(reason string) bool {
	if reason == "" {
		return false
	}
	if tierCooldownReasons[reason] {
		return true
	}
	if tierResettingReasons[reason] {
		return true
	}
	if tierRuntimeDownReasons[reason] {
		return true
	}
	return false
}

// isFailoverReplacementTask reports whether task was enqueued as a tier
// failover replacement: its context carries the failover chain
// (failover_of_task_id / failover_attempt>1). Restamp paths consult it so a
// parked failover row does not affinity-stick back to the member it just
// failed over from.
func isFailoverReplacementTask(task db.AgentTaskQueue) bool {
	if len(task.Context) == 0 {
		return false
	}
	var carrier struct {
		FailoverOfTaskID string `json:"failover_of_task_id"`
		FailoverAttempt  int    `json:"failover_attempt"`
	}
	if err := json.Unmarshal(task.Context, &carrier); err != nil {
		return false
	}
	return carrier.FailoverOfTaskID != "" || carrier.FailoverAttempt > 1
}

// warmAffinitySource is one conversation the next turn could continue: the
// member stamped on it plus the resume facts the session gate judges.
type warmAffinitySource struct {
	tierID        pgtype.UUID
	memberID      pgtype.UUID
	runtimeID     pgtype.UUID
	sessionID     string
	terminalAt    time.Time
	terminalOK    bool
	contextTokens int64
	priorModel    string
	failureReason string
	// threadID is the source row's comment thread (in-flight only), used to
	// keep thread-scoped runtimes inside the current thread.
	threadID string
	// fromThread marks a GetLastTaskSession lookup filtered to the current
	// thread; fromIssue marks the unfiltered (issue-level) lookup, which
	// doubles as the fork parent for thread-scoped runtimes.
	fromThread bool
}

// warmAffinityResolution picks the warm member among eligible before the
// cost ladder. eligible is the candidate set whose tiers are authorized for
// this turn; the caller applies min_difficulty and the quality floor only to
// *fresh* picks, never here — an open warm session is not a new pick.
// triggerCommentID narrows the session lookup to the waking thread when the
// effective policy is thread-scoped. skip disables affinity (failover).
// allowManualOnly admits a manual-only tier that the caller already
// authorized (explicit pick or owner-gated thread preference); the auto
// path passes it only when the Owner gate cleared.
// allowWait lets a busy warm member pin the turn with warm_wait_until while
// its cache is still useful; explicit-pick refinement passes false so a warm
// preference only changes which member is picked, never whether it parks.
// ok=false means "no warm member": run the ladder unchanged.
func (s *TaskService) warmAffinityResolution(
	ctx context.Context,
	agent db.Agent,
	issueID pgtype.UUID,
	triggerCommentID pgtype.UUID,
	skip bool,
	allowManualOnly bool,
	eligible []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
	allowWait bool,
) (tierResolution, bool) {
	var none tierResolution
	if skip || !issueID.Valid || len(eligible) == 0 {
		return none, false
	}
	// An explicit always_new on the agent means no continuity anywhere.
	if ap, err := sessionpolicy.FromAgentConfig(agent.RuntimeConfig); err == nil && ap != nil &&
		ap.Policy != nil && *ap.Policy == sessionpolicy.PolicyAlwaysNew {
		return none, false
	}

	sources, threadRootStr := s.collectWarmSources(ctx, agent, issueID, triggerCommentID, warmLookupKeysFor(eligible, membersByTier))

	eligibleByID := make(map[string]db.ModelTier, len(eligible))
	for _, t := range eligible {
		eligibleByID[util.UUIDToString(t.ID)] = t
	}

	now := time.Now()
	for _, src := range sources {
		if res, ok := s.checkWarmSource(ctx, agent, src, threadRootStr, eligibleByID, membersByTier, runtimes, allowManualOnly, allowWait, now); ok {
			return res, true
		}
	}
	return none, false
}

// warmLookupKey is one candidate route's claim key: the runtime a member runs
// on and the model it would use. M-1014: the enqueue-time lookup is keyed the
// same way a claim is (runtime_id hard filter, model preference), so a newer
// run on another tier cannot hide the session this candidate would resume.
type warmLookupKey struct {
	runtimeID pgtype.UUID
	model     string
}

// warmLookupKeysFor collects the distinct claim keys of every candidate tier
// and member, so collectWarmSources queries each route instead of reading only
// the issue-wide newest session.
func warmLookupKeysFor(tiers []db.ModelTier, membersByTier map[string][]db.ModelTierMember) []warmLookupKey {
	var keys []warmLookupKey
	seen := map[string]bool{}
	add := func(runtimeID pgtype.UUID, model string) {
		if !runtimeID.Valid {
			return
		}
		k := util.UUIDToString(runtimeID) + "|" + sessionpolicy.CanonicalModelID(model)
		if seen[k] {
			return
		}
		seen[k] = true
		keys = append(keys, warmLookupKey{runtimeID: runtimeID, model: model})
	}
	for _, tier := range tiers {
		members := membersByTier[util.UUIDToString(tier.ID)]
		if len(members) == 0 {
			add(tier.RuntimeID, tier.Model)
			continue
		}
		for _, m := range members {
			add(m.RuntimeID, m.Model)
		}
	}
	return keys
}

// collectWarmSources is the shared warm-session lookup for M-935 affinity and
// M-958 sticky binding. Both must judge the same in-flight/terminal sessions
// under the same thread root, otherwise the two paths could disagree about
// whether a cache exists to preserve. M-1014: the session lookup runs once
// per candidate route key (runtime_id + model) just like the claim's, instead
// of an unkeyed newest-first read.
func (s *TaskService) collectWarmSources(
	ctx context.Context, agent db.Agent, issueID pgtype.UUID, triggerCommentID pgtype.UUID, keys []warmLookupKey,
) ([]warmAffinitySource, string) {
	tasks, err := s.Queries.ListTasksByIssue(ctx, issueID)
	if err != nil {
		return nil, ""
	}
	agentKey := util.UUIDToString(agent.ID)
	var mine []db.AgentTaskQueue
	for _, t := range tasks {
		if util.UUIDToString(t.AgentID) == agentKey {
			mine = append(mine, t)
		}
	}
	if len(mine) == 0 {
		return nil, ""
	}

	// Thread root for the waking comment (claim parity: GetLastTaskSession
	// filters on the root, not the comment).
	var threadRoot pgtype.UUID
	var threadRootStr string
	if triggerCommentID.Valid {
		if root, rerr := s.Queries.GetCommentThreadRootID(ctx, triggerCommentID); rerr == nil && root.Valid {
			threadRoot = root
			threadRootStr = util.UUIDToString(root)
		} else {
			threadRoot = triggerCommentID
			threadRootStr = util.UUIDToString(triggerCommentID)
		}
	}

	// 1. The member of the run in flight (newest active row with a stamp).
	var inflight *db.AgentTaskQueue
	for i := range mine {
		t := &mine[i]
		switch t.Status {
		case "queued", "dispatched", "running", "waiting_local_directory":
		default:
			continue
		}
		if !t.TierID.Valid {
			continue
		}
		if inflight == nil || t.CreatedAt.Time.After(inflight.CreatedAt.Time) {
			c := *t
			inflight = &c
		}
	}

	// 2. Newest resumable sessions, thread-filtered and issue-level.
	type sessionLook struct {
		row        db.GetLastTaskSessionRow
		fromThread bool
	}
	var looks []sessionLook
	seenSessions := map[string]bool{}
	appendLook := func(row db.GetLastTaskSessionRow, fromThread bool) {
		if !row.SessionID.Valid {
			return
		}
		k := row.SessionID.String + "|" + util.UUIDToString(row.RuntimeID)
		if fromThread {
			k += "|thread"
		}
		if seenSessions[k] {
			return
		}
		seenSessions[k] = true
		looks = append(looks, sessionLook{row: row, fromThread: fromThread})
	}
	for _, key := range keys {
		params := db.GetLastTaskSessionParams{
			AgentID: agent.ID, IssueID: issueID, RuntimeID: key.runtimeID,
		}
		if key.model != "" {
			params.Model = pgtype.Text{String: key.model, Valid: true}
		}
		if threadRoot.Valid {
			threadParams := params
			threadParams.CommentThreadID = threadRoot
			if prior, perr := s.Queries.GetLastTaskSession(ctx, threadParams); perr == nil {
				appendLook(prior, true)
			}
		}
		if prior, perr := s.Queries.GetLastTaskSession(ctx, params); perr == nil {
			appendLook(prior, false)
		}
	}

	var sources []warmAffinitySource
	if inflight != nil {
		src := warmAffinitySource{
			tierID:        inflight.TierID,
			memberID:      inflight.TierMemberID,
			runtimeID:     inflight.RuntimeID,
			terminalOK:    false,
			failureReason: inflight.FailureReason.String,
		}
		if inflight.CommentThreadID.Valid {
			src.threadID = util.UUIDToString(inflight.CommentThreadID)
		}
		if inflight.ModelOverride.Valid {
			src.priorModel = inflight.ModelOverride.String
		}
		if inflight.SessionID.Valid {
			src.sessionID = inflight.SessionID.String
		}
		sources = append(sources, src)
	}
	for _, l := range looks {
		tierID, memberID, failure := s.warmSessionTier(mine, l.row.SessionID.String)
		if !tierID.Valid {
			continue
		}
		var terminal time.Time
		terminalOK := false
		if l.row.TerminalAt.Valid {
			terminal = l.row.TerminalAt.Time
			terminalOK = true
		}
		sources = append(sources, warmAffinitySource{
			tierID:        tierID,
			memberID:      memberID,
			runtimeID:     l.row.RuntimeID,
			terminalAt:    terminal,
			terminalOK:    terminalOK,
			contextTokens: l.row.LastContextTokens,
			priorModel:    l.row.PriorModel,
			sessionID:     l.row.SessionID.String,
			failureReason: failure,
			fromThread:    l.fromThread,
		})
	}
	return sources, threadRootStr
}

// parkedResumeWarmFlags reports whether the ask/plan resume will continue a
// still-warm session on the parked route, and how long that cache lasts.
// M-1014: the resume is pinned to the parked task's own session (rerun source),
// so it qualifies for the resume_concurrency burst only while that exact
// session is inside its resume window on the parked member's runtime/model —
// judged by the same shared warmth contract the claim applies. Best-effort:
// a lookup failure leaves the resume unstamped rather than failing the answer.
func (s *TaskService) parkedResumeWarmFlags(
	ctx context.Context,
	agent db.Agent,
	issue db.Issue,
	parked db.AgentTaskQueue,
	runtimeID, tierID, memberID pgtype.UUID,
	model string,
) (bool, pgtype.Timestamptz) {
	var none pgtype.Timestamptz
	if !parked.SessionID.Valid || !runtimeID.Valid || !tierID.Valid {
		return false, none
	}
	if !parked.RuntimeID.Valid || util.UUIDToString(parked.RuntimeID) != util.UUIDToString(runtimeID) {
		return false, none
	}
	// A poisoned (resume-unsafe) or tier-failed parked run is not warm.
	if ResumeUnsafeFailure(parked.FailureReason.String, parked.Error.String) {
		return false, none
	}
	if warmAffinityTierFailure(parked.FailureReason.String) {
		return false, none
	}
	rt, err := s.Queries.GetAgentRuntime(ctx, runtimeID)
	if err != nil {
		return false, none
	}
	tier, err := s.Queries.GetModelTierByID(ctx, tierID)
	if err != nil || !tier.Enabled {
		return false, none
	}
	if model == "" && memberID.Valid {
		if member, merr := s.Queries.GetModelTierMember(ctx, memberID); merr == nil {
			model = member.Model
		}
	}
	// Thread root for the parked trigger (claim parity).
	var threadRoot pgtype.UUID
	var threadRootStr string
	if parked.TriggerCommentID.Valid {
		if root, rerr := s.Queries.GetCommentThreadRootID(ctx, parked.TriggerCommentID); rerr == nil && root.Valid {
			threadRoot = root
			threadRootStr = util.UUIDToString(root)
		} else {
			threadRoot = parked.TriggerCommentID
			threadRootStr = util.UUIDToString(parked.TriggerCommentID)
		}
	}
	// prior model / context tokens from the parked row's result.
	ctxTokens, priorModel := priorRunTelemetryFromParked(parked)
	if priorModel == "" {
		priorModel = model
	}
	terminalAt := parked.CreatedAt.Time
	terminalOK := false
	if parked.CompletedAt.Valid {
		terminalAt = parked.CompletedAt.Time
		terminalOK = true
	} else if parked.StartedAt.Valid {
		terminalAt = parked.StartedAt.Time
	}
	// Only a thread-scoped runtime treats the parked row as a thread source.
	// agent_task_queue's trigger stamps comment_thread_id on every
	// comment-triggered task, so an issue-scoped runtime would otherwise be
	// rejected by warmSessionGate's `fromThread && !threadScoped` check even
	// though the claim resumes its issue-newest session. Mirrors the
	// in-flight source in collectWarmSources, which never sets fromThread.
	threadScoped := resolveWarmEffectivePolicy(agent, rt, &tier, model).ThreadScope()
	fromThread := false
	threadID := ""
	if parked.CommentThreadID.Valid {
		threadID = util.UUIDToString(parked.CommentThreadID)
		if threadScoped && threadRoot.Valid && threadID == threadRootStr {
			fromThread = true
		}
	}
	src := warmAffinitySource{
		tierID:        tierID,
		memberID:      memberID,
		runtimeID:     parked.RuntimeID,
		sessionID:     parked.SessionID.String,
		terminalAt:    terminalAt,
		terminalOK:    terminalOK,
		contextTokens: ctxTokens,
		priorModel:    priorModel,
		failureReason: parked.FailureReason.String,
		threadID:      threadID,
		fromThread:    fromThread,
	}
	now := time.Now()
	if src.memberID.Valid && memberID.Valid && util.UUIDToString(src.memberID) != util.UUIDToString(memberID) {
		return false, none
	}
	if !s.warmSessionGate(agent, rt, model, &tier, src, threadRootStr) {
		return false, none
	}
	wait := s.warmWaitUntilFor(agent, rt, src, threadRootStr, now)
	if !wait.Valid {
		return false, none
	}
	return true, wait
}

// warmCacheWindow is the remaining time the daemon would still resume this
// session: the same policy window warmSessionGate used to accept it, capped
// by the fork window for an issue-level fork parent under a thread scope.
func warmCacheWindow(agent db.Agent, rt db.AgentRuntime, src warmAffinitySource, threadRootStr string) time.Duration {
	var agentPolicy *sessionpolicy.Policy
	if ap, err := sessionpolicy.FromAgentConfig(agent.RuntimeConfig); err == nil {
		agentPolicy = ap
	}
	var runtimePolicy *sessionpolicy.Policy
	if rp, err := sessionpolicy.Decode(rt.SessionPolicy); err == nil {
		runtimePolicy = rp
	}
	effective := sessionpolicy.Merge(agentPolicy, runtimePolicy)
	if effective.Policy != nil && *effective.Policy == sessionpolicy.PolicyAlwaysNew {
		return 0
	}
	resume := effective.ResumeMaxIdle()
	if effective.ThreadScope() && threadRootStr != "" && !src.fromThread && src.terminalOK {
		// A fork parent must pass both gates, so its cache window is the
		// tighter of the two — not the fork window alone.
		fork := effective.ForkMaxIdle()
		if fork > 0 && (resume <= 0 || fork < resume) {
			resume = fork
		}
	}
	return resume
}

// warmWaitUntilFor bounds a cache-preserving wait by both the session's own
// cache window and tierParkTimeout. Every warm stamp gets a deadline so the
// claim fence cannot grant burst slots after the cache has gone cold; a wait
// too short to be useful is rejected by the caller, not here.
func (s *TaskService) warmWaitUntilFor(
	agent db.Agent, rt db.AgentRuntime, src warmAffinitySource, threadRootStr string, now time.Time,
) pgtype.Timestamptz {
	window := warmCacheWindow(agent, rt, src, threadRootStr)
	if window <= 0 {
		return pgtype.Timestamptz{}
	}
	deadline := now.Add(window)
	if src.terminalOK {
		deadline = src.terminalAt.Add(window)
	}
	limit := now.Add(s.tierParkTimeout())
	if !deadline.Before(limit) {
		deadline = limit
	}
	return pgtype.Timestamptz{Time: deadline, Valid: true}
}

// warmSessionTier finds the tier/member behind a session id: the newest of
// this agent's rows carrying that session (latest_per_session ordering in
// the query is by terminal time, but the tier stamp rides the row, so read
// the row itself for tier_id/member/failure).
func (s *TaskService) warmSessionTier(mine []db.AgentTaskQueue, sessionID string) (pgtype.UUID, pgtype.UUID, string) {
	var best *db.AgentTaskQueue
	for i := range mine {
		t := &mine[i]
		if !t.SessionID.Valid || t.SessionID.String != sessionID {
			continue
		}
		if best == nil || terminalOf(t).After(terminalOf(best)) {
			c := *t
			best = &c
		}
	}
	if best == nil || !best.TierID.Valid {
		return pgtype.UUID{}, pgtype.UUID{}, ""
	}
	return best.TierID, best.TierMemberID, best.FailureReason.String
}

func terminalOf(t *db.AgentTaskQueue) time.Time {
	for _, ts := range []pgtype.Timestamptz{t.CompletedAt, t.StartedAt, t.DispatchedAt, t.CreatedAt} {
		if ts.Valid {
			return ts.Time
		}
	}
	return time.Time{}
}

// checkWarmSource validates one warm source against the daemon's resume
// table and the resolver's health gates.
func (s *TaskService) checkWarmSource(
	ctx context.Context,
	agent db.Agent,
	src warmAffinitySource,
	threadRootStr string,
	eligibleByID map[string]db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
	allowManualOnly bool,
	allowWait bool,
	now time.Time,
) (tierResolution, bool) {
	var none tierResolution
	tier, ok := eligibleByID[util.UUIDToString(src.tierID)]
	if !ok {
		return none, false // not auto-eligible or below the difficulty gate
	}
	if !tier.Enabled || (tier.ManualOnly && !allowManualOnly) {
		return none, false
	}
	// No quality-floor check: reusing an already-open session is not a fresh
	// pick. The fresh ladder applies requiredTierQuality on its own.
	if warmAffinityTierFailure(src.failureReason) {
		return none, false
	}

	// Resolve the member (or the legacy tier-level path).
	if src.memberID.Valid {
		members := membersByTier[util.UUIDToString(tier.ID)]
		var member *db.ModelTierMember
		for i := range members {
			if util.UUIDToString(members[i].ID) == util.UUIDToString(src.memberID) {
				m := members[i]
				member = &m
				break
			}
		}
		if member == nil {
			return none, false
		}
		return s.checkWarmMember(ctx, agent, tier, *member, src, threadRootStr, runtimes, allowWait, now)
	}
	// Legacy tier without members.
	if tierCoolingDown(tier.CooldownUntil, now) {
		return none, false
	}
	if !tier.RuntimeID.Valid {
		return none, false
	}
	rt, ok := runtimes[util.UUIDToString(tier.RuntimeID)]
	if !ok || !isRuntimeClaimable(rt) {
		return none, false
	}
	if !s.warmSessionGate(agent, rt, tier.Model, &tier, src, threadRootStr) {
		return none, false
	}
	wait := s.warmWaitUntilFor(agent, rt, src, threadRootStr, now)
	if !wait.Valid {
		return none, false
	}
	free, err := LegacyTierFreeSlots(ctx, s.FeatureFlags, s.Queries, tier, hourQuotaAdjustedRuntime(tier.CostModel, tier.ProviderSlots, rt))
	if err != nil {
		return none, false
	}
	if free <= 0 && (src.sessionID == "" || !allowWait || !wait.Time.After(now.Add(30*time.Second))) {
		return none, false // no cache to keep, explicit pick, or near-expired cache
	}
	res := tierResolutionFor(tierAvailability{tier: tier, runtime: rt}, false, !tier.Quality.Valid)
	res.isWarmResume = true
	res.warmWaitUntil = wait
	return res, true
}

// checkWarmMember validates a warm tier member: health gates first (cheap),
// session gate last.
func (s *TaskService) checkWarmMember(
	ctx context.Context,
	agent db.Agent,
	tier db.ModelTier,
	member db.ModelTierMember,
	src warmAffinitySource,
	threadRootStr string,
	runtimes map[string]db.AgentRuntime,
	allowWait bool,
	now time.Time,
) (tierResolution, bool) {
	var none tierResolution
	if !member.Enabled || tierCoolingDown(member.CooldownUntil, now) || !member.RuntimeID.Valid {
		return none, false
	}
	rt, ok := runtimes[util.UUIDToString(member.RuntimeID)]
	if !ok || !isRuntimeClaimable(rt) {
		return none, false
	}
	if !s.warmSessionGate(agent, rt, member.Model, &tier, src, threadRootStr) {
		return none, false
	}
	wait := s.warmWaitUntilFor(agent, rt, src, threadRootStr, now)
	if !wait.Valid {
		return none, false
	}
	// M-958: a task resuming this member's warm session may use its
	// resume_concurrency burst; fresh tasks in the ladder may not.
	free, err := MemberFreeSlotsForKind(ctx, s.FeatureFlags, s.Queries, member, hourQuotaAdjustedRuntime(tier.CostModel, member.ProviderSlots, rt), true)
	if err != nil {
		return none, false
	}
	if free <= 0 && (src.sessionID == "" || !allowWait || !wait.Time.After(now.Add(30*time.Second))) {
		return none, false
	}
	res := tierResolutionForMember(tierMemberAvailability{tier: tier, member: member, runtime: rt}, false, !tier.Quality.Valid)
	res.isWarmResume = true
	res.warmWaitUntil = wait
	return res, true
}

// resolveWarmEffectivePolicy resolves the shared warmth policy through the
// same precedence the claim uses (Agent > tier explicit > Runtime > model
// default; M-1008), so the warm gate, warmCacheWindow callers and the
// daemon's session gate agree on scope and ceiling to the token.
func resolveWarmEffectivePolicy(agent db.Agent, rt db.AgentRuntime, tier *db.ModelTier, candidateModel string) sessionpolicy.Policy {
	var agentPolicy *sessionpolicy.Policy
	if ap, err := sessionpolicy.FromAgentConfig(agent.RuntimeConfig); err == nil {
		agentPolicy = ap
	}
	var runtimePolicy *sessionpolicy.Policy
	if rp, err := sessionpolicy.Decode(rt.SessionPolicy); err == nil {
		runtimePolicy = rp
	}
	var tierCeiling *int64
	provider := rt.Provider
	if tier != nil {
		if tier.ContextCeilingTokens.Valid {
			ceiling := int64(tier.ContextCeilingTokens.Int32)
			tierCeiling = &ceiling
		}
		if tier.Provider != "" {
			provider = tier.Provider
		}
	}
	return sessionpolicy.ResolveEffective(agentPolicy, runtimePolicy, tierCeiling, provider, candidateModel, 0)
}

// warmSessionGate judges one candidate: server-only pre-checks (runtime
// match, thread membership, fork-parent window) stay here; the shared
// sessionpolicy warmth contract owns policy, idle window, context ceiling
// and model, exactly as the daemon's session gate judges them.
func (s *TaskService) warmSessionGate(
	agent db.Agent,
	rt db.AgentRuntime,
	candidateModel string,
	tier *db.ModelTier,
	src warmAffinitySource,
	threadRootStr string,
) bool {
	effective := resolveWarmEffectivePolicy(agent, rt, tier, candidateModel)
	// Same runtime: the claim resumes only when prior.RuntimeID ==
	// task.RuntimeID. A member repointed to another runtime (or a session
	// from a retired runtime) is a cold cache.
	if src.runtimeID.Valid && util.UUIDToString(src.runtimeID) != util.UUIDToString(rt.ID) {
		return false
	}
	threadScoped := effective.ThreadScope()

	// A thread-filtered session source is only valid for thread-scoped
	// runtimes. Under an issue scope the claim resumes the issue-newest
	// session, so affinity must judge the same row — never an older
	// thread-local one.
	if src.fromThread && !threadScoped {
		return false
	}

	// Thread scope: an in-flight run on another thread is a different
	// conversation. A thread-filtered session source is inside the thread
	// by construction.
	if threadScoped && threadRootStr != "" {
		if !src.fromThread && src.threadID != "" && src.threadID != threadRootStr {
			return false
		}
		// An issue-level source under a thread scope is the fork parent:
		// judge it by the fork window. A slightly negative age is clock
		// skew and still reads as warm.
		if !src.fromThread && src.terminalOK {
			forkMax := effective.ForkMaxIdle()
			if forkMax <= 0 {
				return false
			}
			if age := time.Since(src.terminalAt); age > forkMax {
				return false
			}
		}
	}

	// Shared warmth contract (M-1009): policy, resume window, ceiling and
	// model are judged by sessionpolicy.EvaluateWarmth, the same table the
	// daemon applies, so stamp and claim cannot disagree. Fork parents
	// passed the fork window above and must still fit the resume window
	// here — the tighter of the two wins. An in-flight source has no end
	// time yet: EndUnknownResumable keeps it judgeable on policy/model
	// (a reconfigured member is a cold cache) without demanding a
	// terminal time. Pinned/parked sources never reach here (blocked rows
	// are invisible to GetLastTaskSession and in-flight excludes blocked).
	var endedAt time.Time
	endUnknownResumable := false
	if src.terminalOK {
		endedAt = src.terminalAt
	} else {
		endUnknownResumable = true
	}
	verdict := sessionpolicy.EvaluateWarmth(sessionpolicy.WarmthInput{
		Policy:              effective,
		Now:                 time.Now(),
		EndedAt:             endedAt,
		ContextTokens:       src.contextTokens,
		PriorModel:          src.priorModel,
		Model:               candidateModel,
		EndUnknownResumable: endUnknownResumable,
	})
	return verdict.Warm
}

// warmMemberInTier refines an already-chosen tier (Role thread preference,
// explicit pick) to its warm member. The tier choice stands; only the
// member inside it may change to the run-in-flight / resumable-session
// member when that member is healthy and the daemon would resume it. The
// caller has already authorized the tier — including a manual-only tier
// (owner-gated explicit pick or thread preference) — so manual-only is
// admitted here; the auto ladder never reaches this helper.
func (s *TaskService) warmMemberInTier(
	ctx context.Context,
	agent db.Agent,
	tier db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
	issueID pgtype.UUID,
	triggerCommentID pgtype.UUID,
) (tierResolution, bool) {
	var none tierResolution
	if !tier.Enabled {
		return none, false
	}
	// allowManualOnly=true: the caller already authorized this tier.
	// allowWait=false: an explicit pick may refine the member but still
	// parks when that member is busy, as before.
	res, ok := s.warmAffinityResolution(ctx, agent, issueID, triggerCommentID, false, true, []db.ModelTier{tier}, membersByTier, runtimes, false)
	if !ok {
		return none, false
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(tier.ID) {
		return none, false
	}
	return res, true
}

// priorRunTelemetryFromParked mirrors handler.priorRunTelemetry for a parked
// task row: last request context size and resolved model from the result
// JSONB, falling back to the task's model override.
func priorRunTelemetryFromParked(parked db.AgentTaskQueue) (int64, string) {
	var stamped struct {
		LastContextTokens int64  `json:"last_context_tokens"`
		Model             string `json:"model"`
	}
	if len(parked.Result) > 0 {
		_ = json.Unmarshal(parked.Result, &stamped)
	}
	model := strings.TrimSpace(stamped.Model)
	if model == "" && parked.ModelOverride.Valid {
		model = strings.TrimSpace(parked.ModelOverride.String)
	}
	return stamped.LastContextTokens, model
}
