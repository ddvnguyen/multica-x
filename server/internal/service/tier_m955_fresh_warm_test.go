package service

// M-955: two gaps in the warm-session-first rule. A chat turn lost its warm
// session when the session's tier was outside the fresh ladder, and a turn that
// starts a fresh session was still stamped as a warm resume.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// A chat keeps its warm session when its tier is gated out of the fresh ladder.
func TestM955ChatWarmTierOutsideFreshLadder(t *testing.T) {
	for _, tc := range []struct{ name, set string }{
		{"min_difficulty", "min_difficulty = 5"},
		{"not auto-pickable", "auto_pick = false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newChat1067Setup(t)
			if _, err := w.s.pool.Exec(context.Background(),
				`UPDATE model_tier_role SET `+tc.set+` WHERE tier_id = $1`, w.warmTier.ID); err != nil {
				t.Fatalf("gate warm tier: %v", err)
			}
			cold, err := w.chatResolve(t, TierTriggerOverride{})
			if err != nil {
				t.Fatalf("resolve cold chat: %v", err)
			}
			m958WantTier(t, cold, w.cheapTier, "gated tier is not a fresh pick")

			w.seedChatWarmSession(t, "sess-m955-gated", nil)
			res, err := w.chatResolve(t, TierTriggerOverride{})
			if err != nil {
				t.Fatalf("resolve warm chat: %v", err)
			}
			m958WantTier(t, res, w.warmTier, "chat keeps its warm session")
			if !res.isWarmResume || util.UUIDToString(res.memberID) != util.UUIDToString(w.warmMember.ID) {
				t.Fatalf("want a warm resume on the session's member, got %+v", res)
			}

			excluded, err := w.chatResolve(t, TierTriggerOverride{
				ExcludeMemberIDs: map[string]bool{util.UUIDToString(w.warmMember.ID): true},
			})
			if err != nil {
				t.Fatalf("resolve excluded: %v", err)
			}
			m958WantTier(t, excluded, w.cheapTier, "an excluded member is not loaded back in")
		})
	}
}

// Loading the conversation's own tier must not open a manual-only tier to a
// turn that no Owner triggered.
func TestM955ChatManualOnlyWarmTierStaysOwnerGated(t *testing.T) {
	w := newChat1067Setup(t)
	w.seedChatWarmSession(t, "sess-m955-manual", nil)
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier SET manual_only = true WHERE id = $1`, w.warmTier.ID); err != nil {
		t.Fatalf("set manual_only: %v", err)
	}
	auto, err := w.chatResolve(t, TierTriggerOverride{})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m958WantTier(t, auto, w.cheapTier, "manual-only tier without an owner")
	owner, err := w.chatResolve(t, TierTriggerOverride{Requester: util.MustParseUUID(w.s.fx.UserID)})
	if err != nil {
		t.Fatalf("resolve as owner: %v", err)
	}
	m958WantTier(t, owner, w.warmTier, "owner continues the manual-only session")
}

// A fresh turn resumes nothing: a chat runs the fresh ladder, and an issue keeps
// its bound tier without the warm stamp.
func TestM955FreshSessionIsNeverWarm(t *testing.T) {
	t.Run("chat enqueue", func(t *testing.T) {
		w := newChat1067Setup(t)
		w.seedChatWarmSession(t, "sess-m955-fresh-chat", nil)
		task, err := w.s.svc.EnqueueChatTask(context.Background(), w.chat, util.MustParseUUID(w.s.fx.UserID), true)
		if err != nil {
			t.Fatalf("enqueue fresh chat: %v", err)
		}
		if task.IsWarmResume || task.WarmWaitUntil.Valid {
			t.Fatalf("fresh chat turn stamped warm: %v / %v", task.IsWarmResume, task.WarmWaitUntil)
		}
		if util.UUIDToString(task.TierID) != util.UUIDToString(w.cheapTier.ID) {
			t.Fatalf("fresh chat tier = %s, want the ladder's pick", util.UUIDToString(task.TierID))
		}
	})
	t.Run("bound issue", func(t *testing.T) {
		w := newWarm935Setup(t)
		m958Bind(t, w, "auto", w.warmTier, w.warmMember)
		w.seedWarmSession(t, "sess-m955-fresh-issue", nil)
		if res := w.resolve(t, TierTriggerOverride{}); !res.isWarmResume {
			t.Fatalf("control: want a warm resume, got %+v", res)
		}
		res := w.resolve(t, TierTriggerOverride{FreshSession: true})
		wantTier935(t, w, res, w.warmTier, w.warmMember, "fresh turn keeps the bound tier")
		if res.isWarmResume || res.warmWaitUntil.Valid {
			t.Fatalf("fresh issue turn stamped warm: %+v", res)
		}
	})
}

// A parked chat row resolves again against its own conversation.
func TestM955ParkedChatRestamp(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fresh bool
	}{{"continues the warm session", false}, {"fresh stays fresh", true}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newChat1067Setup(t)
			ctx := context.Background()
			w.seedChatWarmSession(t, "sess-m955-parked", nil)
			id := w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
				"chat_session_id":     util.UUIDToString(w.chat.ID),
				"runtime_id":          nil,
				"tier_parked":         true,
				"status":              "queued",
				"force_fresh_session": tc.fresh,
			})
			parked, err := w.s.qq.GetAgentTask(ctx, util.MustParseUUID(id))
			if err != nil {
				t.Fatalf("load parked row: %v", err)
			}
			got, ok := w.s.svc.restampQueuedTierTask(ctx, parked)
			if !ok {
				t.Fatal("parked chat row was not restamped")
			}
			want := w.warmTier
			if tc.fresh {
				want = w.cheapTier
			}
			if util.UUIDToString(got.TierID) != util.UUIDToString(want.ID) || got.IsWarmResume == tc.fresh {
				t.Fatalf("restamp = tier %s warm %v, want %s warm %v",
					util.UUIDToString(got.TierID), got.IsWarmResume, want.Name, !tc.fresh)
			}
		})
	}
}

// Every rerun row carries force_fresh_session for older claim handlers, but a
// plain rerun resumes its exact source session and must stay warm.
func TestM955StartsFreshSession(t *testing.T) {
	source := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	for _, tc := range []struct {
		name string
		task db.AgentTaskQueue
		want bool
	}{
		{"ordinary turn", db.AgentTaskQueue{}, false},
		{"context reset", db.AgentTaskQueue{ForceFreshSession: true}, true},
		{"plain rerun", db.AgentTaskQueue{ForceFreshSession: true, RerunOfTaskID: source}, false},
		{"fresh rerun", db.AgentTaskQueue{ForceFreshSession: true, RerunOfTaskID: source,
			Context: []byte(`{"fresh_rerun":true}`)}, true},
	} {
		if got := taskStartsFreshSession(tc.task); got != tc.want {
			t.Errorf("%s: fresh = %v, want %v", tc.name, got, tc.want)
		}
	}
}
