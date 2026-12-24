package service

// M-955 follow-ups: a cold bound member that is full falls to a healthy
// sibling of the same tier, and a stale stamped row keeps its warm flags in
// step with the fresh resolution.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// fillMember955 caps a member at one slot and occupies it with a running task.
func fillMember955(t *testing.T, w *warm935Setup, member db.ModelTierMember, rt pgtype.UUID) {
	t.Helper()
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier_member SET provider_slots = 1, resume_concurrency = 0 WHERE id = $1`, member.ID); err != nil {
		t.Fatalf("set member slots: %v", err)
	}
	w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(rt),
		"tier_id":        util.UUIDToString(member.TierID),
		"tier_member_id": util.UUIDToString(member.ID),
		"status":         "running",
	})
}

// A cold turn bound to a full member keeps the tier when a sibling member has
// a free slot, and only releases the identity when no sibling can take it.
func TestM955ColdBoundFullMemberTriesSiblings(t *testing.T) {
	w := newWarm935Setup(t)
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	fillMember955(t, w, w.warmMember, w.rtWarm)
	// The running task above is an in-flight warm source; FreshSession makes
	// the turn cold (the established idiom), which is what this test exercises.
	cold := TierTriggerOverride{FreshSession: true}

	// No sibling: the identity is released to the ladder (unchanged).
	res := w.resolve(t, cold)
	m958WantTier(t, res, w.cheapTier, "no sibling: ladder takes over")

	sibling := seedTierMember(t, w.s.qq, util.UUIDToString(w.warmTier.ID), util.UUIDToString(w.rtCheap),
		"warm935", "m-warm935", 1, 99)
	res = w.resolve(t, cold)
	wantTier935(t, w, res, w.warmTier, sibling, "free sibling keeps the tier")
	if res.isWarmResume {
		t.Fatalf("sibling pick is cold, got warm resume: %+v", res)
	}

	// A cooling sibling is not healthy and is skipped.
	if _, err := w.s.pool.Exec(context.Background(),
		`UPDATE model_tier_member SET cooldown_until = now() + interval '10 minutes' WHERE id = $1`, sibling.ID); err != nil {
		t.Fatalf("cool sibling: %v", err)
	}
	res = w.resolve(t, cold)
	m958WantTier(t, res, w.cheapTier, "cooling sibling is skipped")
}

// A stale row whose re-resolve lands on the same tier+member picks up the warm
// flags of the fresh resolution instead of keeping the stamped ones.
func TestM955StaleSameTierRefreshesWarmFlags(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	m958Bind(t, w, "auto", w.warmTier, w.warmMember)
	w.seedWarmSession(t, "sess-m955-stale", nil)
	fillMember955(t, w, w.warmMember, w.rtWarm)

	id := w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtWarm),
		"tier_id":        util.UUIDToString(w.warmTier.ID),
		"tier_member_id": util.UUIDToString(w.warmMember.ID),
		"status":         "queued",
		"is_warm_resume": false,
	})
	task, err := w.s.qq.GetAgentTask(ctx, util.MustParseUUID(id))
	if err != nil {
		t.Fatalf("load queued row: %v", err)
	}
	got, outcome := w.s.svc.moveStaleStampedTierTask(ctx, task)
	if outcome != staleMoveStay {
		t.Fatalf("outcome = %v, want stay (same tier)", outcome)
	}
	if !got.IsWarmResume || !got.WarmWaitUntil.Valid {
		t.Fatalf("warm flags not refreshed: warm=%v wait=%v", got.IsWarmResume, got.WarmWaitUntil)
	}
	stored, err := w.s.qq.GetAgentTask(ctx, util.MustParseUUID(id))
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !stored.IsWarmResume || !stored.WarmWaitUntil.Valid {
		t.Fatalf("stored row not refreshed: warm=%v wait=%v", stored.IsWarmResume, stored.WarmWaitUntil)
	}
}

// MoveQueuedTierTask writes the warm flags it is given instead of clearing them.
func TestM955MoveQueuedTierTaskCarriesWarmFlags(t *testing.T) {
	w := newWarm935Setup(t)
	ctx := context.Background()
	id := w.s.fx.Task(t, util.UUIDToString(w.eng.ID), testutil.Cols{
		"issue_id": w.issue, "runtime_id": util.UUIDToString(w.rtCheap),
		"tier_id":        util.UUIDToString(w.cheapTier.ID),
		"tier_member_id": util.UUIDToString(w.cheapMember.ID),
		"status":         "queued",
	})
	wait := pgtype.Timestamptz{Time: time.Now().Add(20 * time.Minute), Valid: true}
	moved, err := w.s.qq.MoveQueuedTierTask(ctx, db.MoveQueuedTierTaskParams{
		ID: util.MustParseUUID(id), OldRuntimeID: w.rtCheap,
		RuntimeID: w.rtWarm, TierID: w.warmTier.ID, TierMemberID: w.warmMember.ID,
		IsWarmResume: true, WarmWaitUntil: wait,
	})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	if !moved.IsWarmResume || !moved.WarmWaitUntil.Valid {
		t.Fatalf("move cleared warm flags: warm=%v wait=%v", moved.IsWarmResume, moved.WarmWaitUntil)
	}
}
