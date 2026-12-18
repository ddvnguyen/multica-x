package service

// M-1014 (P1-3, Architect): DB-backed acceptance tests that every enqueue path
// which continues a run stamps IsWarmResume=true and a valid WarmWaitUntil when
// a still-warm session exists on the resolved tier/member/runtime: issue wakeup
// (Role), issue handoff, ask/plan answer resume, and delegated-failure recovery.

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// assertM1014Warm asserts a warm-resume continuation: the row carries a valid
// is_warm_resume=true, a warm_wait_until deadline still in the future, and the
// resolved tier/member/runtime binding.
func assertM1014Warm(t *testing.T, what string, task db.AgentTaskQueue, wantTier, wantMember, wantRuntime pgtype.UUID) {
	t.Helper()
	if !task.IsWarmResume {
		t.Fatalf(`%s: is_warm_resume = false, want true`, what)
	}
	if !task.WarmWaitUntil.Valid {
		t.Fatalf(`%s: warm_wait_until is NULL, want a valid deadline`, what)
	}
	if !task.WarmWaitUntil.Time.After(time.Now()) {
		t.Fatalf(`%s: warm_wait_until = %s, want after now`, what, task.WarmWaitUntil.Time)
	}
	if util.UUIDToString(task.TierID) != util.UUIDToString(wantTier) {
		t.Fatalf(`%s: tier = %s, want %s`, what, util.UUIDToString(task.TierID), util.UUIDToString(wantTier))
	}
	if util.UUIDToString(task.TierMemberID) != util.UUIDToString(wantMember) {
		t.Fatalf(`%s: tier_member = %s, want %s`, what, util.UUIDToString(task.TierMemberID), util.UUIDToString(wantMember))
	}
	if util.UUIDToString(task.RuntimeID) != util.UUIDToString(wantRuntime) {
		t.Fatalf(`%s: runtime = %s, want %s`, what, util.UUIDToString(task.RuntimeID), util.UUIDToString(wantRuntime))
	}
}

// A Role event wakeup fired while the Role tier still holds a warm session
// stamps the continuation run warm-resume (M-1014).
func TestM1014WakeupEnqueueStampsWarmResume(t *testing.T) {
	s, ws := roleWakeSetup(t)
	ctx := context.Background()
	tier, role := roleWakeRole(t, s, ws, `m1014 wake`)
	issueID := util.MustParseUUID(s.fx.Issue(t, `m1014 wake issue`, testutil.Cols{}))
	member := seedTierMember(t, s.qq, util.UUIDToString(tier.ID), util.UUIDToString(tier.RuntimeID), `m1014`, `m-m1014-wake`, 0, 99)

	// A completed run on the same Role session: the wakeup continuation may
	// keep the cache, so it must carry the warm stamp.
	s.fx.Task(t, util.UUIDToString(role.ID), testutil.Cols{
		`issue_id`:       util.UUIDToString(issueID),
		`runtime_id`:     util.UUIDToString(tier.RuntimeID),
		`tier_id`:        util.UUIDToString(tier.ID),
		`tier_member_id`: util.UUIDToString(member.ID),
		`session_id`:     fmt.Sprintf(`sess-m1014-wake-%d`, time.Now().UnixNano()),
		`status`:         `completed`,
		`model_override`: `m-m1014-wake`,
		`completed_at`:   testutil.Raw(`now()`),
	})

	w, err := ws.Create(ctx, issueID, util.MustParseUUID(s.fx.UserID), pgtype.UUID{}, WakeupInput{
		AgentID: util.UUIDToString(role.ID), Kind: `event`, Mode: `continuous`,
		EventTypes: []string{`comment.created`}, Instruction: `Watch comments`,
	})
	if err != nil {
		t.Fatalf(`create wakeup: %v`, err)
	}
	// The comment trigger creates the receipt the dispatch consumes.
	s.fx.Comment(t, util.UUIDToString(issueID), `hello`)
	if err := ws.dispatch(ctx, w); err != nil {
		t.Fatalf(`dispatch wakeup: %v`, err)
	}
	task := roleWakeTask(t, s, w.ID)
	assertM1014Warm(t, `wakeup`, task, tier.ID, member.ID, tier.RuntimeID)
}

// An issue handoff continues the issue's run, so the enqueued row carries the
// warm stamp when the resolved tier still holds a warm session (M-1014).
func TestM1014IssueHandoffEnqueueStampsWarmResume(t *testing.T) {
	ctx := context.Background()
	w := newWarm935Setup(t)
	w.seedWarmSession(t, fmt.Sprintf(`sess-m1014-handoff-%d`, time.Now().UnixNano()), nil)
	issue, err := w.s.qq.GetIssue(ctx, util.MustParseUUID(w.issue))
	if err != nil {
		t.Fatalf(`load issue: %v`, err)
	}

	prepared, err := w.s.svc.PrepareIssueHandoff(ctx, issue, w.eng.ID, util.MustParseUUID(w.s.fx.UserID))
	if err != nil {
		t.Fatalf(`prepare handoff: %v`, err)
	}
	if !prepared.tierWarmResume {
		t.Fatal(`prepared handoff is not warm-resume; the fixture lost its warm session`)
	}
	if !prepared.tierWarmWaitUntil.Valid {
		t.Fatal(`prepared handoff carries no warm deadline`)
	}

	tx, err := w.s.pool.Begin(ctx)
	if err != nil {
		t.Fatalf(`begin: %v`, err)
	}
	defer tx.Rollback(ctx)
	task, err := w.s.svc.EnqueuePreparedIssueHandoffInTx(ctx, w.s.qq.WithTx(tx), issue, pgtype.UUID{}, prepared)
	if err != nil {
		t.Fatalf(`enqueue handoff: %v`, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf(`commit: %v`, err)
	}
	w.s.fx.Cleanup(t, `DELETE FROM agent_task_queue WHERE id=$1`, util.UUIDToString(task.ID))
	assertM1014Warm(t, `handoff`, task, w.warmTier.ID, w.warmMember.ID, w.rtWarm)
}

// answerParkedAskPlan seeds a running parked task on the warm member
// (extra cols tweak the row, e.g. its trigger/thread stamps), parks it on a
// question card and answers the card, returning the resume task.
func answerParkedAskPlan(t *testing.T, w *warm935Setup, extra testutil.Cols) *db.AgentTaskQueue {
	t.Helper()
	ctx := context.Background()
	cols := testutil.Cols{
		`issue_id`:       w.issue,
		`runtime_id`:     util.UUIDToString(w.rtWarm),
		`tier_id`:        util.UUIDToString(w.warmTier.ID),
		`tier_member_id`: util.UUIDToString(w.warmMember.ID),
		`session_id`:     fmt.Sprintf(`sess-m1014-askplan-%d`, time.Now().UnixNano()),
		`status`:         `running`,
		`started_at`:     testutil.Raw(`now()`),
		`model_override`: `m-warm935`,
	}
	for k, v := range extra {
		cols[k] = v
	}
	parkedID := util.MustParseUUID(w.s.fx.Task(t, util.UUIDToString(w.eng.ID), cols))
	parked, err := w.s.qq.GetAgentTask(ctx, parkedID)
	if err != nil {
		t.Fatalf(`load parked task: %v`, err)
	}
	workspaceID := util.MustParseUUID(w.s.wsID)
	card, err := w.s.svc.CreateQuestionCard(ctx, parked, workspaceID, `pick one`,
		json.RawMessage(`[{"id":"q1","question":"Which one?","options":["{label:a}","{label:b}"]}]`), `wait`, nil)
	if err != nil {
		t.Fatalf(`create question card: %v`, err)
	}
	w.s.fx.Cleanup(t, `DELETE FROM agent_question_card WHERE id=$1`, util.UUIDToString(card.ID))
	if _, err := w.s.svc.BlockTaskForAskPlan(ctx, parkedID, EvidenceQuestionAnswer, card.ID, WaitReasonAskPlan); err != nil {
		t.Fatalf(`block for ask plan: %v`, err)
	}
	_, resume, err := w.s.svc.AnswerQuestionCard(ctx, card.ID, workspaceID, util.MustParseUUID(w.s.fx.UserID), `member`, json.RawMessage(`{"q1":["a"]}`))
	if err != nil {
		t.Fatalf(`answer question card: %v`, err)
	}
	if resume == nil {
		t.Fatal(`answer produced no resume task`)
	}
	if util.UUIDToString(resume.RerunOfTaskID) != util.UUIDToString(parked.ID) {
		t.Fatalf(`resume rerun_of = %s, want parked %s`, util.UUIDToString(resume.RerunOfTaskID), util.UUIDToString(parked.ID))
	}
	w.s.fx.Cleanup(t, `DELETE FROM agent_task_queue WHERE id=$1`, util.UUIDToString(resume.ID))
	return resume
}

// Answering a parked ask/plan card resumes the run pinned to the parked
// session; that continuation is warm while the parked session's cache window
// is still open (M-1014).
func TestM1014AskPlanAnswerResumeStampsWarmResume(t *testing.T) {
	w := newWarm935Setup(t)
	resume := answerParkedAskPlan(t, w, nil)
	assertM1014Warm(t, `ask plan resume`, *resume, w.warmTier.ID, w.warmMember.ID, w.rtWarm)
}

// The common live shape: the parked run was itself comment-triggered, so
// agent_task_queue's trigger stamped trigger_comment_id and
// comment_thread_id on it. The fixture runtime carries no session_policy,
// i.e. issue scope — the parked row must not be judged as a thread source,
// or warmSessionGate rejects it (`fromThread && !threadScoped`) and the
// resume loses its warm stamp (Architect re-review on PR #605).
func TestM1014AskPlanAnswerResumeCommentTriggeredStampsWarmResume(t *testing.T) {
	w := newWarm935Setup(t)
	commentID := w.s.fx.Comment(t, w.issue, `parked trigger`)
	resume := answerParkedAskPlan(t, w, testutil.Cols{
		`trigger_comment_id`: commentID,
		`comment_thread_id`:  commentID,
	})
	assertM1014Warm(t, `ask plan comment-triggered resume`, *resume, w.warmTier.ID, w.warmMember.ID, w.rtWarm)
}

// A worker run failing with a non-retryable agent error wakes the coordinator
// through delegated-failure recovery; that recovery continues the
// coordinator's run and must stamp the warm-resume flags (M-1014).
func TestM1014DelegatedFailureRecoveryStampsWarmResume(t *testing.T) {
	ctx := context.Background()
	f, svc := seedDelegatedFailureFixture(t)
	runtimeID := util.MustParseUUID(f.runtimeID)
	fx := testutil.New(f.pool, f.workspaceID, f.userID)

	// Enable tiers on the coordinator with one zero-cost tier carrying one
	// member: the warm session then wins the ladder, the same shape the
	// warm-affinity resolver tests use.
	fx.Cleanup(t, `UPDATE agent SET use_tiers = false WHERE id = $1`, f.coordinator)
	if _, err := f.pool.Exec(ctx, `UPDATE agent SET use_tiers = true WHERE id = $1`, f.coordinator); err != nil {
		t.Fatalf(`enable use_tiers: %v`, err)
	}
	qq := db.New(f.pool)
	tierRow, err := qq.CreateModelTier(ctx, db.CreateModelTierParams{
		WorkspaceID: util.MustParseUUID(f.workspaceID), Name: fmt.Sprintf(`m1014-delegated-%d`, time.Now().UnixNano()),
		Idx: 0, RuntimeID: runtimeID, Provider: `m1014`, Model: `m-m1014-delegated`,
		ProviderSlots: 99, Enabled: true, Quality: pgtype.Int4{Int32: 60, Valid: true},
	})
	if err != nil {
		t.Fatalf(`create tier: %v`, err)
	}
	fx.Cleanup(t, `DELETE FROM model_tier_role WHERE tier_id = $1`, util.UUIDToString(tierRow.ID))
	fx.Cleanup(t, `DELETE FROM model_tier_member WHERE tier_id = $1`, util.UUIDToString(tierRow.ID))
	fx.Cleanup(t, `DELETE FROM model_tier WHERE id = $1`, util.UUIDToString(tierRow.ID))
	member := seedTierMember(t, qq, util.UUIDToString(tierRow.ID), f.runtimeID, `m1014`, `m-m1014-delegated`, 0, 99)
	if _, err := f.pool.Exec(ctx, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2)`, f.coordinator, util.UUIDToString(tierRow.ID)); err != nil {
		t.Fatalf(`select tier: %v`, err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE model_tier SET cost = '0' WHERE id = $1`, util.UUIDToString(tierRow.ID)); err != nil {
		t.Fatalf(`zero tier cost: %v`, err)
	}

	// A completed coordinator session on the tier member: the recovery run
	// continues that conversation, so it may resume it.
	sessionID := fmt.Sprintf(`sess-m1014-delegated-%d`, time.Now().UnixNano())
	fx.Insert(t, `agent_task_queue`, testutil.Cols{
		`agent_id`:       f.coordinator,
		`runtime_id`:     f.runtimeID,
		`issue_id`:       f.issueID,
		`status`:         `completed`,
		`session_id`:     sessionID,
		`tier_id`:        util.UUIDToString(tierRow.ID),
		`tier_member_id`: util.UUIDToString(member.ID),
		`model_override`: `m-m1014-delegated`,
		`completed_at`:   testutil.Raw(`now()`),
	})

	failedID := f.insertWorkerTask(t, `running`, ``, 1, 2)
	failed, err := svc.FailTask(ctx, failedID, `upstream capacity exhausted`, ``, ``, ``, `agent_error.process_failure`, false, ``, ``)
	if err != nil {
		t.Fatalf(`fail worker task: %v`, err)
	}
	if failed == nil {
		t.Fatal(`FailTask returned no task`)
	}
	var recoveryID string
	if err := f.pool.QueryRow(ctx,
		`SELECT id::text FROM agent_task_queue WHERE trigger_evidence_kind = 'delegated_failure' AND trigger_evidence_ref_id = $1`,
		util.UUIDToString(failed.ID)).Scan(&recoveryID); err != nil {
		t.Fatalf(`load recovery task: %v`, err)
	}
	recovery, err := qq.GetAgentTask(ctx, util.MustParseUUID(recoveryID))
	if err != nil {
		t.Fatalf(`load recovery row: %v`, err)
	}
	fx.Cleanup(t, `DELETE FROM agent_task_queue WHERE id = $1`, recoveryID)
	assertM1014Warm(t, `delegated recovery`, recovery, tierRow.ID, member.ID, runtimeID)
}
