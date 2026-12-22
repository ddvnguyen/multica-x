package service

// M-1067 (Slice B): chat session warm-first + IsWarmResume/WarmWaitUntil
// parity with the issue path.
//
// These tests pin the acceptance criteria from the M-1067 brief:
//   - multi-turn Auto chat reuses the warm chat session instead of the fresh
//     ladder (the shared resolver stamps IsWarmResume/WarmWaitUntil),
//   - an explicit tier pick wins and is not replaced by the warm session,
//   - a busy warm chat member pins with warm_wait_until rather than spilling,
//   - a cold/new chat uses the fresh ladder,
//   - the chat resolver runs on the chat scope only: a warm ISSUE session on
//     the same agent/tier does not answer for a chat that has none.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// chat1067Setup mirrors warm935Setup but keeps the chat session and its
// history, so the chat-scoped resolver can be driven through EnqueueChatTask
// the way production does (and through chatTierResolution for the unit cases).
type chat1067Setup struct {
	t           *testing.T
	s           *tier423Setup
	eng         db.Agent
	cheapTier   db.ModelTier
	warmTier    db.ModelTier
	cheapMember db.ModelTierMember
	warmMember  db.ModelTierMember
	rtCheap     pgtype.UUID
	rtWarm      pgtype.UUID
	chat        db.ChatSession
}

func newChat1067Setup(t *testing.T) *chat1067Setup {
	t.Helper()
	s := tier423Fixture(t)
	s.svc.FeatureFlags = roleFlagService(true, s.wsID)
	ctx := context.Background()
	rtCheap := s.runtime(t, "m1067 cheap rt")
	rtWarm := s.runtime(t, "m1067 warm rt")
	eng := s.agentWithRole(t, "m1067 eng", rtCheap, "engineer")
	cheap := s.tier(t, "m1067-cheap", 0, rtCheap, []string{"engineer"}, false, i32(60))
	warm := s.tier(t, "m1067-warm", 1, rtWarm, []string{"engineer"}, false, i32(60))
	s.selectTiers(t, eng, cheap, warm)
	setTierCost888(t, s, cheap, "1")
	setTierCost888(t, s, warm, "10")
	cheapMember := seedTierMember(t, s.qq, util.UUIDToString(cheap.ID), util.UUIDToString(rtCheap), "m1067", "m-m1067", 0, 99)
	warmMember := seedTierMember(t, s.qq, util.UUIDToString(warm.ID), util.UUIDToString(rtWarm), "m1067", "m-m1067", 0, 99)
	eng, err := s.qq.GetAgent(ctx, eng.ID)
	if err != nil {
		t.Fatalf("reload agent: %v", err)
	}
	// A chat session the conversation continues in. The first turn has no
	// prior session; later turns carry the one the previous turn created.
	chat, err := s.qq.CreateChatSession(ctx, db.CreateChatSessionParams{
		WorkspaceID: util.MustParseUUID(s.wsID),
		AgentID:     eng.ID,
		CreatorID:   util.MustParseUUID(s.fx.UserID),
		Title:       "m1067 chat",
	})
	if err != nil {
		t.Fatalf("create chat session: %v", err)
	}
	return &chat1067Setup{t: t, s: s, eng: eng, cheapTier: cheap, warmTier: warm,
		cheapMember: cheapMember, warmMember: warmMember,
		rtCheap: rtCheap, rtWarm: rtWarm, chat: chat}
}

// seedChatWarmSession records a completed chat turn on the warm member.
func (w *chat1067Setup) seedChatWarmSession(t *testing.T, sessionID string, over testutil.Cols) {
	t.Helper()
	cols := testutil.Cols{
		"chat_session_id": util.UUIDToString(w.chat.ID),
		"runtime_id":      util.UUIDToString(w.rtWarm),
		"tier_id":         util.UUIDToString(w.warmTier.ID),
		"tier_member_id":  util.UUIDToString(w.warmMember.ID),
		"session_id":      sessionID,
		"status":          "completed",
		"model_override":  "m-m1067",
		"completed_at":    testutil.Raw("now()"),
	}
	for k, v := range over {
		cols[k] = v
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), cols)
}

// chatResolve resolves one chat turn the way both chat enqueue paths do: the
// shared tier resolver with a chat-session conversation scope.
func (w *chat1067Setup) chatResolve(t *testing.T, override TierTriggerOverride) (tierResolution, error) {
	t.Helper()
	override.ChatSessionID = w.chat.ID
	res, _, _, err := w.s.svc.applyTierResolutionWithOverride(context.Background(), w.eng,
		pgtype.UUID{}, nil, override, pgtype.UUID{})
	return res, err
}

// TestM1067ChatWarmReusesSession: a second Auto turn on a chat whose previous
// turn ended on the warm member must reuse that member warm, not the cheaper
// tier — the exact bug the brief describes.
func TestM1067ChatWarmReusesSession(t *testing.T) {
	w := newChat1067Setup(t)
	w.seedChatWarmSession(t, "sess-chat-m1067", nil)

	res, err := w.chatResolve(t, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve chat turn: %v", err)
	}
	if !res.isWarmResume {
		t.Fatalf("chat auto turn: is_warm_resume = false, want true (reuse the warm chat session)")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.warmTier.ID) {
		t.Fatalf("chat auto turn: tier = %s, want %s (the warm member beats the cheaper ladder)",
			tierName423(t, w.s, res.tierID), w.warmTier.Name)
	}
	if util.UUIDToString(res.memberID) != util.UUIDToString(w.warmMember.ID) {
		t.Fatalf("chat auto turn: member = %s, want %s", util.UUIDToString(res.memberID), util.UUIDToString(w.warmMember.ID))
	}
	if !res.warmWaitUntil.Valid || !res.warmWaitUntil.Time.After(time.Now()) {
		t.Fatalf("chat warm stamp: warm_wait_until = %v, want a future deadline", res.warmWaitUntil)
	}
}

// TestM1067ChatBusyWarmWaits: when the warm chat member has no free slot but
// its cache window is still open, the turn pins (warm_wait_until) instead of
// dropping to the cheaper tier.
func TestM1067ChatBusyWarmWaits(t *testing.T) {
	w := newChat1067Setup(t)
	// Fill the warm member: its slots are 0 in the fixture's 99-capacity
	// convention, so a second running task is what makes it full.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"chat_session_id": util.UUIDToString(w.chat.ID),
		"runtime_id":      util.UUIDToString(w.rtWarm),
		"tier_id":         util.UUIDToString(w.warmTier.ID),
		"tier_member_id":  util.UUIDToString(w.warmMember.ID),
		"session_id":      "sess-chat-m1067-busy",
		"status":          "running",
		"model_override":  "m-m1067",
		"completed_at":    testutil.Raw("now()"),
	})
	res, err := w.chatResolve(t, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve chat turn: %v", err)
	}
	if !res.isWarmResume {
		t.Fatalf("busy warm chat member: is_warm_resume = false, want true (pin and wait)")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.warmTier.ID) {
		t.Fatalf("busy warm chat member: tier = %s, want %s (must not spill cold)",
			tierName423(t, w.s, res.tierID), w.warmTier.Name)
	}
	if !res.warmWaitUntil.Valid || !res.warmWaitUntil.Time.After(time.Now()) {
		t.Fatalf("busy warm chat member: warm_wait_until = %v, want a future park deadline", res.warmWaitUntil)
	}
}

// TestM1067ChatColdUsesLadder: a chat with no warm session runs the fresh
// ladder (cheaper tier), not a warm tier.
func TestM1067ChatColdUsesLadder(t *testing.T) {
	w := newChat1067Setup(t)
	w.seedChatWarmSession(t, "sess-chat-m1067-cold", testutil.Cols{
		"completed_at": testutil.Raw("now() - interval '2 hours'"),
	})
	res, err := w.chatResolve(t, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve chat turn: %v", err)
	}
	if res.isWarmResume {
		t.Fatalf("cold chat: is_warm_resume = true, want false")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.cheapTier.ID) {
		t.Fatalf("cold chat: tier = %s, want %s (fresh ladder)", tierName423(t, w.s, res.tierID), w.cheapTier.Name)
	}
}

// TestM1067ChatExplicitPickWins: an explicit tier pick on a chat that has a
// warm session elsewhere must run the picked tier and not be replaced by the
// warm one.
func TestM1067ChatExplicitPickWins(t *testing.T) {
	w := newChat1067Setup(t)
	w.seedChatWarmSession(t, "sess-chat-m1067", nil)

	// Explicit pick of the cheap tier (the cheaper, cold one) while the warm
	// tier holds a session: the pick must win, not the warm member.
	res, err := w.chatResolve(t, TierTriggerOverride{TierID: w.cheapTier.ID})
	if err != nil {
		t.Fatalf("resolve chat turn with explicit pick: %v", err)
	}
	if res.isWarmResume {
		t.Fatalf("explicit pick: is_warm_resume = true, want false (a pick is a new session)")
	}
	if util.UUIDToString(res.tierID) != util.UUIDToString(w.cheapTier.ID) {
		t.Fatalf("explicit pick: tier = %s, want %s", tierName423(t, w.s, res.tierID), w.cheapTier.Name)
	}
	if res.warmWaitUntil.Valid {
		t.Fatalf("explicit pick: warm_wait_until = %v, want NULL", res.warmWaitUntil)
	}
}

// TestM1067ChatIgnoresIssueWarmSession: the chat scope must not resolve from
// an issue-scoped warm session. The issue's warm session on the warm member
// is real, but the chat has none, so the chat turn must use the fresh ladder.
func TestM1067ChatIgnoresIssueWarmSession(t *testing.T) {
	w := newChat1067Setup(t)
	// Warm session on the SAME agent/tier but attached to an issue, not the
	// chat: the chat scope must not pick it up.
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id":       w.s.fx.Issue(t, "m1067 companion issue", testutil.Cols{"priority": "low"}),
		"runtime_id":     util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"session_id":     "sess-issue-m1067",
		"status":         "completed",
		"model_override": "m-m1067",
		"completed_at":   testutil.Raw("now()"),
	})
	res, err := w.chatResolve(t, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve chat turn: %v", err)
	}
	if res.isWarmResume {
		t.Fatalf("chat with no chat session but a warm issue session: is_warm_resume = true, want false (wrong scope)")
	}
}

// TestM1067ChatQueuedWhenNoCapacity: when no enabled chat tier has capacity
// and none is warm, the resolution queues (queuedOnly) rather than erroring,
// so the enqueue inserts a runtime-less row that promotion re-resolves.
func TestM1067ChatQueuedWhenNoCapacity(t *testing.T) {
	w := newChat1067Setup(t)
	// Take both runtimes offline: nothing is claimable and there is no warm
	// session, so the turn must be queued rather than failed.
	for _, rt := range []pgtype.UUID{w.rtWarm, w.rtCheap} {
		if _, err := w.s.pool.Exec(context.Background(),
			`UPDATE agent_runtime SET status='offline', last_seen_at=now() WHERE id=$1`,
			rt); err != nil {
			t.Fatalf("go offline: %v", err)
		}
	}
	override := TierTriggerOverride{ChatSessionID: w.chat.ID}
	res, parked, queuedOnly, err := w.s.svc.applyTierResolutionWithOverride(context.Background(), w.eng,
		pgtype.UUID{}, nil, override, pgtype.UUID{})
	if err != nil || !queuedOnly {
		t.Fatalf("no-capacity chat: got (res=%v, parked=%v, queuedOnly=%v, err=%v), want queuedOnly=true", res, parked, queuedOnly, err)
	}
	if util.UUIDToString(res.runtimeID) != "" {
		t.Fatalf("no-capacity chat: runtime = %s, want none (the row queues for promotion)", util.UUIDToString(res.runtimeID))
	}
	_ = fmt.Sprintf
}
