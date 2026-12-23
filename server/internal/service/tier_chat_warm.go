package service

// M-1067: chat session warm-first parity with the issue path.
//
// The issue resolver (M-1066) can only look at issue-scoped rows: its
// collectWarmSources reads agent_task_queue by issue_id. A chat turn has no
// issue, so without this file every Auto chat turn ran the fresh ladder
// blind to the session the conversation is already open on.
//
// This file supplies the chat-scoped session lookup to the ONE warm-first
// gate (warmFirstForConversation in tier_warm_first.go): it reuses the SAME
// checkWarmSource gate but scopes the session lookup to chat_session_id. The
// shared resolver stamps is_warm_resume / warm_wait_until onto the chat task
// so the daemon resumes that exact session. Three facts
// decide whether the gate applies:
//   - an explicit tier or runtime/model override wins and binds (it is a new
//     pick, not a reuse),
//   - SkipWarmAffinity (a failover replacement) and FreshSession (a context
//     reset, so the turn resumes nothing) skip it, exactly like issues,
//   - a fresh chat session (no prior session) runs the ordinary ladder.
//
// Chat is difficulty-unaware and carries no issue binding: reuse is
// sticky-by-conversation, so the conversation's own warm session wins for any
// agent/tier pair that has an open one.

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// chatWarmAffinityScope is the conversation identity a chat turn resolves
// against: the chat session it is continuing.
type chatWarmAffinityScope struct {
	chatSessionID pgtype.UUID
}

// chatWarmAffinityResolution is warmAffinityResolution for a chat turn.
//
// It returns the warm member with isWarmResume=true (and warmWaitUntil when
// the member is busy) or ok=false so the caller runs the fresh Auto ladder.
// scope.chatSessionID keys the session lookup; a turn without a chat session
// has no conversation to reuse and runs the fresh ladder.
func (s *TaskService) chatWarmAffinityResolution(
	ctx context.Context,
	agent db.Agent,
	scope chatWarmAffinityScope,
	override TierTriggerOverride,
	eligible []db.ModelTier,
	membersByTier map[string][]db.ModelTierMember,
	runtimes map[string]db.AgentRuntime,
	allowWait bool,
) (tierResolution, bool) {
	if s == nil || s.Queries == nil || len(eligible) == 0 {
		return tierResolution{}, false
	}
	if override.ignoresWarmSession() || override.TierID.Valid || override.RuntimeID.Valid || override.Model != "" {
		// An explicit pick or a one-off runtime/model override is a new
		// session by definition: it must not be replaced by an old session.
		return tierResolution{}, false
	}
	if !scope.chatSessionID.Valid {
		return tierResolution{}, false
	}

	allowManualOnly := s.boundManualOnlyAuthorized(ctx, agent.WorkspaceID, override)

	// The conversation's own identity: when several tiers hold a session on
	// this chat, prefer the tier the previous turn used, so a turn that has
	// been on tier A keeps A rather than hopping to a newer B just because B
	// was idle longer.
	if preferred := s.chatPreferredTier(ctx, agent, scope); preferred != nil {
		eligible = prependTier(eligible, *preferred)
	}
	members, rtByID := s.withMissingTierMembers(ctx, eligible, membersByTier, runtimes)
	// M-1079: failover exclusions bind the members loaded here too.
	eligible, members = filterExcludedTierMembers(override, eligible, members)
	if len(eligible) == 0 {
		return tierResolution{}, false
	}

	// Chat sessions have no thread: the warm lookup is session-wide, so
	// the thread root passed to the gate is empty.
	sources, _ := s.collectWarmSourcesForChat(ctx, agent, scope)

	eligibleByID := make(map[string]db.ModelTier, len(eligible))
	for _, t := range eligible {
		eligibleByID[util.UUIDToString(t.ID)] = t
	}
	now := time.Now()
	for _, src := range sources {
		if res, ok := s.checkWarmSource(ctx, agent, src, "", eligibleByID, members, rtByID, allowManualOnly, allowWait, now); ok {
			return res, true
		}
	}
	return tierResolution{}, false
}

// chatPreferredTier returns the tier that most recently carried a task on this
// chat, when it is in the candidate list. Chat has no binding table by design
// (M-1067: no new table); the last warm task row is the reliable conversation
// identity and is already what warmAffinitySource reuses. nil when the chat
// has no stamped row yet.
func (s *TaskService) chatPreferredTier(ctx context.Context, agent db.Agent, scope chatWarmAffinityScope) *db.ModelTier {
	if s == nil || s.Queries == nil || !scope.chatSessionID.Valid {
		return nil
	}
	rows, err := s.Queries.ListChatTasks(ctx, db.ListChatTasksParams{
		ChatSessionID: scope.chatSessionID, AgentID: agent.ID,
	})
	if err != nil || len(rows) == 0 {
		return nil
	}
	// The tier row itself needs the workspace; the chat session carries it
	// (a deleted/retired session still owns the conversation it came from).
	workspaceID, err := s.chatWorkspaceID(ctx, scope.chatSessionID)
	if err != nil {
		return nil
	}
	for i := range rows {
		if !rows[i].TierID.Valid {
			continue
		}
		tier, terr := s.Queries.GetModelTierInWorkspace(ctx, db.GetModelTierInWorkspaceParams{
			ID:          rows[i].TierID,
			WorkspaceID: workspaceID,
		})
		if terr == nil && tier.Enabled {
			return &tier
		}
	}
	return nil
}

// chatWorkspaceID returns the workspace of one chat session.
func (s *TaskService) chatWorkspaceID(ctx context.Context, chatSessionID pgtype.UUID) (pgtype.UUID, error) {
	session, err := s.Queries.GetChatSession(ctx, chatSessionID)
	if err != nil {
		return pgtype.UUID{}, err
	}
	return session.WorkspaceID, nil
}

// prependTier moves a tier to the front without duplicating it.
func prependTier(tiers []db.ModelTier, t db.ModelTier) []db.ModelTier {
	for i := range tiers {
		if util.UUIDToString(tiers[i].ID) == util.UUIDToString(t.ID) {
			if i == 0 {
				return tiers
			}
			out := make([]db.ModelTier, 0, len(tiers))
			out = append(out, t)
			out = append(out, tiers[:i]...)
			out = append(out, tiers[i+1:]...)
			return out
		}
	}
	return append([]db.ModelTier{t}, tiers...)
}

// collectWarmSourcesForChat is collectWarmSources with the chat scope: the
// in-flight scan is identical (the newest active row with a tier stamp) and
// the terminal-session lookups are scoped to one chat session. Chat rows carry
// no issue, so an issue-keyed read would return nothing for them.
func (s *TaskService) collectWarmSourcesForChat(
	ctx context.Context,
	agent db.Agent,
	scope chatWarmAffinityScope,
) ([]warmAffinitySource, string) {
	if s == nil || s.Queries == nil || !scope.chatSessionID.Valid {
		return nil, ""
	}

	rows := s.chatWarmRows(ctx, agent, scope)
	mine := make([]db.AgentTaskQueue, 0, len(rows))
	agentKey := util.UUIDToString(agent.ID)
	for _, t := range rows {
		if util.UUIDToString(t.AgentID) == agentKey {
			mine = append(mine, t)
		}
	}
	if len(mine) == 0 {
		return nil, ""
	}

	// 1. The run in flight (newest active row with a stamp). Same rule as the
	// issue path: a run in flight owns the session it is writing and pins it.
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

	// 2. Newest resumable session on this chat. GetLastChatTaskSession is the
	// authoritative per-session selection for chat (it excludes retired and
	// resume-unsafe sessions and returns the runtime), so it is one lookup —
	// the same session the daemon's claim would resume. The route keys only
	// decide which candidate tiers can host it.
	var looks []db.GetLastChatTaskSessionRow
	seen := map[string]bool{}
	appendLook := func(row db.GetLastChatTaskSessionRow) {
		if !row.SessionID.Valid {
			return
		}
		k := row.SessionID.String + "|" + util.UUIDToString(row.RuntimeID)
		if seen[k] {
			return
		}
		seen[k] = true
		looks = append(looks, row)
	}
	prior, perr := s.Queries.GetLastChatTaskSession(ctx, db.GetLastChatTaskSessionParams{
		ChatSessionID: scope.chatSessionID,
	})
	if perr == nil {
		appendLook(prior)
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
		if inflight.SessionID.Valid {
			src.sessionID = inflight.SessionID.String
		}
		if inflight.ModelOverride.Valid {
			src.priorModel = inflight.ModelOverride.String
		}
		sources = append(sources, src)
	}
	for _, l := range looks {
		tierID, memberID, failure := s.warmSessionTier(mine, l.SessionID.String)
		if !tierID.Valid {
			continue
		}
		// GetLastChatTaskSession returns the session id and runtime but not the
		// terminal time or model telemetry. Read the newest chat row carrying
		// that session so the shared warmth gate judges the real idle window
		// and model, exactly as it does on the issue path (a two-hour-old chat
		// must not look just-ended).
		var terminal time.Time
		terminalOK := false
		priorModel, contextTokens := "", int64(0)
		if row := chatSessionRow(mine, l.SessionID.String); row != nil {
			contextTokens, priorModel = priorRunTelemetryFromParked(*row)
			if priorModel == "" && row.ModelOverride.Valid {
				priorModel = row.ModelOverride.String
			}
			if row.CompletedAt.Valid {
				terminal, terminalOK = row.CompletedAt.Time, true
			} else {
				terminal = terminalOf(row)
			}
		}
		sources = append(sources, warmAffinitySource{
			tierID:        tierID,
			memberID:      memberID,
			runtimeID:     l.RuntimeID,
			sessionID:     l.SessionID.String,
			terminalAt:    terminal,
			terminalOK:    terminalOK,
			contextTokens: contextTokens,
			priorModel:    priorModel,
			failureReason: failure,
		})
	}
	return sources, ""
}

// chatSessionRow is the newest chat task row carrying sessionID, used to
// recover the terminal time / telemetry that GetLastChatTaskSession omits.
func chatSessionRow(mine []db.AgentTaskQueue, sessionID string) *db.AgentTaskQueue {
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
	return best
}

// chatWarmRows returns this agent's task rows on the chat session (the
// conversation's own history), newest first. Unfiltered like ListTasksByIssue
// for the same reason: the chat scope is already the narrowing.
func (s *TaskService) chatWarmRows(ctx context.Context, agent db.Agent, scope chatWarmAffinityScope) []db.AgentTaskQueue {
	if !scope.chatSessionID.Valid {
		return nil
	}
	rows, _ := s.Queries.ListChatTasks(ctx, db.ListChatTasksParams{
		ChatSessionID: scope.chatSessionID, AgentID: agent.ID,
	})
	return rows
}
