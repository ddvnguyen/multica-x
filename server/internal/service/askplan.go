// Package service — S1-A1 (M-118): ask/plan services.
//
// The server half of the ask/plan parity feature (plan v1, Architect-approved
// with amendments 1–3). Semantics ported from moct-dsh-team-room @ fefa9c3
// (plan-tools.ts / decision-tools.ts); storage and code are not.
//
// Lifecycle, one parked run each:
//
//	ask    : agent POSTs questions → card 'open' + inbox 'agent_question'
//	         + task running→blocked ("awaiting human"), returns immediately.
//	answer : human answers the open card (single answer, CAS) → resume task
//	         enqueued with rerun_of_task_id = the parked task; the daemon
//	         claim resolves prior_session_id from that named source, so the
//	         run resumes the parked session.
//	plan   : agent creates a draft (planning gate), writes revision-fenced
//	         sections, submits → plan 'in_review' + inbox 'plan_review' +
//	         task blocked. Verdicts: approve (plan rendered into the issue
//	         description), changes_requested (≥1 comment or note), cancel
//	         (frees the issue for a new plan) — each then resumes the run.
//
// The parked task is NOT terminal. It leaves blocked via human cancel (which
// withdraws the card / cancels the plan — amendment 3), issue/agent teardown,
// or — since M-131 — the ask/plan timeout sweeper, which reaps it only while
// its evidence is still open and only after the effective timeout: withdraw /
// cancel through the same settle, cancel the parked task, escalate to the
// project lead. An answered park is never a candidate (first answer wins), no
// run is ever cancelled outright, and no resume is ever written with a notice.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/attribution"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/inbox"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/dbid"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// Evidence kinds stamped on the parked task and on the resume task, so the
// daemon prompt can render the answer/verdict block and the UI can jump from
// a task to its card. Free-text column (184 attribution) — no migration.
const (
	EvidenceQuestionAnswer = "question_answer"
	EvidencePlanVerdict    = "plan_verdict"
)

// Planning statuses: a plan may be proposed only while the issue is still
// being designed (team-room's assertPlanningPhase, mapped to Multica keys).
var planningStatuses = map[string]bool{
	"backlog":   true,
	"todo":      true,
	"planing_2": true,
}

// WaitReasonAskPlan is the short hint parked tasks carry next to their status.
const WaitReasonAskPlan = "awaiting human answer"

// Who decided a question card (agent_question_card.answered_by_type).
// AnsweredByAgent is the project lead answering on the Owner's behalf after
// the M-332 escalation; AnsweredByAutoDefault is the M-709 timeout sweeper
// applying the asker's own declared defaults (no person decided; answered_by
// stays NULL); everything else is a member's own answer.
const (
	AnsweredByMember      = "member"
	AnsweredByAgent       = "agent"
	AnsweredByAutoDefault = "auto_default"
)

// ErrQuestionCardClosed / ErrPlanClosed / ErrPlanStaleRevision are business
// outcomes, never 500s: the card was already answered, the plan already final,
// or the caller fenced on an older revision (port of team-room's
// stale_doc_revision). Handlers map them to 409 with the current value.
var (
	ErrQuestionCardClosed   = errors.New("question card is no longer open")
	ErrPlanClosed           = errors.New("plan is final and no longer changes")
	ErrPlanStaleRevision    = errors.New("plan changed since this revision")
	ErrPlanNotInReview      = errors.New("plan is not awaiting a verdict")
	ErrPlanNeedsComment     = errors.New("changes_requested needs at least one comment or a note")
	ErrPlanNotPlanning      = errors.New("a plan is proposed only while the issue is backlog, todo or planing_2 with no other active task")
	ErrTaskNotRunning       = errors.New("task is not running")
	ErrParkedAgentArchived  = errors.New("parked agent is archived; resume run cannot be enqueued")
	ErrParkedAgentNoRuntime = errors.New("parked agent has no runtime; resume run cannot be enqueued")
)

// BlockTaskForAskPlan parks a running task: running → blocked, settling any
// pending supplements in the same transaction (the daemon interrupts the run,
// so a pending steer can never be delivered — same atomicity invariant the
// terminal paths hold), then reconciles the agent to idle and broadcasts
// task:blocked. The CAS on 'running' makes a double submit a no-op.
func (s *TaskService) BlockTaskForAskPlan(ctx context.Context, taskID pgtype.UUID, evidenceKind string, evidenceRefID pgtype.UUID, waitReason string) (*db.AgentTaskQueue, error) {
	var task *db.AgentTaskQueue
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		blocked, err := qtx.BlockAgentTask(ctx, db.BlockAgentTaskParams{
			ID:                   taskID,
			TriggerEvidenceKind:  pgtype.Text{String: evidenceKind, Valid: evidenceKind != ""},
			TriggerEvidenceRefID: evidenceRefID,
			WaitReason:           pgtype.Text{String: waitReason, Valid: waitReason != ""},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskNotRunning
		}
		if err != nil {
			return fmt.Errorf("block task: %w", err)
		}
		task = &blocked
		// Blocked is not terminal for GC, but the turn is over for supplements.
		if _, err := qtx.SettleTerminalTaskSupplements(ctx, []pgtype.UUID{taskID}); err != nil {
			return fmt.Errorf("settle supplements on block: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.ReconcileAgentStatus(ctx, task.AgentID)
	s.broadcastTaskEvent(ctx, protocol.EventTaskBlocked, *task)
	slog.Info("task blocked awaiting human",
		"task_id", util.UUIDToString(task.ID),
		"issue_id", util.UUIDToString(task.IssueID),
		"evidence_kind", evidenceKind,
	)
	return task, nil
}

// RecordBlockedTaskSession is the daemon's park report: the daemon observed
// the blocked status on its cancel poll, interrupted the local agent, and
// reports the session it had built so the answer's resume run can continue
// it. Idempotent — the status CAS means a late report after cancellation or a
// duplicate changes nothing.
func (s *TaskService) RecordBlockedTaskSession(ctx context.Context, taskID pgtype.UUID, sessionID, workDir string) (*db.AgentTaskQueue, error) {
	params := db.SetBlockedTaskSessionParams{
		ID:        taskID,
		SessionID: pgtype.Text{String: sessionID, Valid: sessionID != ""},
		WorkDir:   pgtype.Text{String: workDir, Valid: workDir != ""},
	}
	task, err := s.Queries.SetBlockedTaskSession(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		// Not blocked (cancelled/completed first, or never blocked): the park
		// report is advisory; dropping it preserves the documented degradation
		// (the answer run starts fresh).
		slog.Info("park report dropped: task not blocked", "task_id", util.UUIDToString(taskID))
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("record blocked task session: %w", err)
	}
	slog.Info("parked task session recorded",
		"task_id", util.UUIDToString(taskID),
		"session_recorded", task.SessionID.Valid,
	)
	return &task, nil
}

// SettleParkedAskPlanForTasks withdraws every open question card and cancels
// every open plan owned by the given task batch (Architect amendment 3). The
// cancel paths call it inside their transaction, next to
// SettleTerminalTaskState, so a cancelled parked task can never leave a card
// that looks answerable. No-op for tasks that never parked.
func SettleParkedAskPlanForTasks(ctx context.Context, q *db.Queries, tasks []db.AgentTaskQueue) error {
	if len(tasks) == 0 {
		return nil
	}
	ids := make([]pgtype.UUID, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.ID)
	}
	if err := q.WithdrawQuestionCardsByTask(ctx, ids); err != nil {
		return fmt.Errorf("withdraw parked question cards: %w", err)
	}
	if err := q.CancelPlansByTask(ctx, ids); err != nil {
		return fmt.Errorf("cancel parked plans: %w", err)
	}
	return nil
}

// CreateQuestionCard inserts the open card for a running task's ask. The card
// is created before BlockTask so the evidence ref exists when the task parks;
// the handler orders the calls and rolls nothing back on block failure (a
// task that finished mid-ask keeps its card, which a human can still read —
// answering it then fails the CAS, which is honest).
func (s *TaskService) CreateQuestionCard(ctx context.Context, task db.AgentTaskQueue, workspaceID pgtype.UUID, contextText string, questions json.RawMessage, timeoutAction string, timeoutSeconds *int32) (db.AgentQuestionCard, error) {
	if timeoutAction != "auto_approve" {
		timeoutAction = "wait"
	}
	params := db.CreateAgentQuestionCardParams{
		ID:               dbid.NewV7(),
		WorkspaceID:      workspaceID,
		IssueID:          task.IssueID,
		TaskID:           task.ID,
		AgentID:          task.AgentID,
		Context:          pgtype.Text{String: contextText, Valid: contextText != ""},
		Questions:        questions,
		TriggerCommentID: task.TriggerCommentID,
		TimeoutAction:    timeoutAction,
	}
	if timeoutSeconds != nil {
		params.TimeoutSeconds = pgtype.Int4{Int32: *timeoutSeconds, Valid: true}
	}
	card, err := s.Queries.CreateAgentQuestionCard(ctx, params)
	if err != nil {
		return db.AgentQuestionCard{}, fmt.Errorf("create question card: %w", err)
	}
	return card, nil
}

// AnswerQuestionCard stores the single answer and resumes the parked run.
//
// M-500: the answer CAS commits FIRST, on its own, and the resume enqueue
// follows. The old single-transaction shape rolled the answer back when a
// comment trigger (or the escalation lead run) already held the pending slot,
// so the human's answer was silently lost (409 run_already_queued) and the
// queued run executed with the stale trigger text and no [ANSWER]. Now the
// answer always lands; when the resume slot is taken the pending run carries
// the handoff instead (AttachAskPlanAnswerToPendingTask), and the daemon
// prompt renders the answer block for it. The CAS on 'open' still makes a
// second answer ErrQuestionCardClosed → 409.
//
// answeredByType is "member" for the Owner (or any workspace member) and
// "agent" for the project lead answering on the Owner's behalf after the
// M-332 escalation. It travels to the row so the resumed run and the Decisions
// surfaces never present a lead's pick as the Owner's own.
func (s *TaskService) AnswerQuestionCard(ctx context.Context, cardID, workspaceID, answeredBy pgtype.UUID, answeredByType string, answers json.RawMessage) (db.AgentQuestionCard, *db.AgentTaskQueue, error) {
	switch answeredByType {
	case AnsweredByAgent, AnsweredByAutoDefault:
	default:
		answeredByType = AnsweredByMember
	}
	answered, err := s.Queries.AnswerAgentQuestionCard(ctx, db.AnswerAgentQuestionCardParams{
		ID:             cardID,
		Answers:        answers,
		AnsweredBy:     answeredBy,
		AnsweredByType: answeredByType,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AgentQuestionCard{}, nil, ErrQuestionCardClosed
	}
	if err != nil {
		return db.AgentQuestionCard{}, nil, fmt.Errorf("answer question card: %w", err)
	}
	card := answered
	resumeTask, err := s.resumeAnsweredQuestionCard(ctx, card, answers, answeredBy)
	if err != nil {
		return card, nil, err
	}
	return card, resumeTask, nil
}

// AutoApproveParkedQuestionCard is M-709's opt-in timeout path: an open
// 'auto_approve' card whose deadline has passed is answered with the default
// option each question declared. The status CAS in AnswerAgentQuestionCard is
// the first-answer-wins gate, so an Owner answer that commits first makes this
// a clean no-op. answered_by stays NULL and answered_by_type records
// 'auto_default': no person decided. The resume, mirror and inbox housekeeping
// are shared with every other answer path.
func (s *TaskService) AutoApproveParkedQuestionCard(ctx context.Context, cardID pgtype.UUID) (bool, error) {
	card, err := s.Queries.GetAgentQuestionCard(ctx, cardID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load question card: %w", err)
	}
	if card.Status != "open" || card.TimeoutAction != "auto_approve" {
		return false, nil
	}
	answers, err := buildDefaultAnswers(card.Questions)
	if err != nil {
		// Fail closed: a malformed card is never auto-answered.
		slog.Warn("ask auto-approve skipped: cannot build defaults",
			"card_id", util.UUIDToString(card.ID), "error", err)
		return false, nil
	}
	answered, err := s.Queries.AnswerAgentQuestionCard(ctx, db.AnswerAgentQuestionCardParams{
		ID:             card.ID,
		Answers:        answers,
		AnsweredBy:     pgtype.UUID{Valid: false},
		AnsweredByType: AnsweredByAutoDefault,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// The Owner answered first; this is the documented no-op.
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auto-approve question card: %w", err)
	}
	if _, err := s.resumeAnsweredQuestionCard(ctx, answered, answers, pgtype.UUID{Valid: false}); err != nil {
		return true, err
	}
	slog.Info("ask card auto-approved its defaults",
		"card_id", util.UUIDToString(answered.ID),
		"issue_id", util.UUIDToString(answered.IssueID),
		"task_id", util.UUIDToString(answered.TaskID),
	)
	return true, nil
}

// resumeAnsweredQuestionCard runs the post-answer side effects every answer
// path shares: the resume run (or the pending-slot handoff), the queued-event
// broadcast, inbox archival and the thread mirror.
func (s *TaskService) resumeAnsweredQuestionCard(ctx context.Context, card db.AgentQuestionCard, answers json.RawMessage, answeredBy pgtype.UUID) (*db.AgentTaskQueue, error) {
	// M-691: the answer is committed from here on, so every return path must
	// leave the thread record. Defer the mirror so it runs once, after the
	// resume attempt, on success and failure alike.
	defer s.mirrorQuestionAnswerToThread(ctx, card, answers)
	parked, err := s.Queries.GetAgentTask(ctx, card.TaskID)
	if err != nil {
		return nil, fmt.Errorf("load parked task: %w", err)
	}
	issue, err := s.Queries.GetIssue(ctx, parked.IssueID)
	if err != nil {
		return nil, fmt.Errorf("load issue: %w", err)
	}
	narrator := ""
	if card.AnsweredByType == AnsweredByAgent {
		// A lead's answer is the lead's, not the Owner's: naming it in the
		// handoff is what keeps the resumed run from treating an inference
		// as a recorded Owner decision.
		if agent, err := s.Queries.GetAgent(ctx, card.AnsweredBy); err == nil {
			narrator = agent.Name
		} else {
			narrator = "the project lead"
		}
	}
	note := renderQuestionAnswerHandoff(card, answers, narrator)
	resumeTask, err := s.enqueueAskPlanResumeTask(ctx, issue, parked, EvidenceQuestionAnswer, card.ID, note, answeredBy, false)
	if err != nil {
		if errors.Is(err, ErrDuplicatePendingTask) {
			// M-500: a comment trigger or the escalation lead run holds the
			// pending slot. The answer is already committed, so attach the
			// handoff to that run instead of losing the answer.
			attached, attachErr := s.attachAskPlanHandoffToPendingTask(ctx, s.Queries, issue, parked.AgentID, EvidenceQuestionAnswer, card.ID, note)
			if attachErr != nil {
				return nil, attachErr
			}
			if attached == nil {
				// The pending run drained between the enqueue and the
				// attach; retry the resume enqueue once so the answer
				// still resumes a run.
				retry, retryErr := s.enqueueAskPlanResumeTask(ctx, issue, parked, EvidenceQuestionAnswer, card.ID, note, answeredBy, false)
				if retryErr != nil {
					return nil, retryErr
				}
				resumeTask = retry
			} else {
				resumeTask = *attached
			}
		} else {
			return nil, err
		}
	}
	postAskPlanResumeCommit(ctx, s, resumeTask)
	// M-928: the answer is committed and the resume (or the pending run
	// carrying the handoff) is enqueued, so the park is no longer a live
	// human wait. Settle it terminal — best-effort: the answer already
	// landed and must not fail because the settle did.
	s.settleParkedAskPlanTask(ctx, parked.ID)
	// M-333: the answer closed the card, so its ask inbox rows are stale for
	// every member. Archive them now (post-commit — a failure leaves them for
	// the lazy sweep on list) with the parked task id, which also resolves the
	// timeout-escalation row once M-332 lets the lead answer an escalated card.
	if err := inbox.ArchiveResolvedAskPlan(ctx, s.Queries, s.Bus,
		util.UUIDToString(card.WorkspaceID), util.UUIDToString(card.IssueID),
		[]string{util.UUIDToString(card.TaskID)}); err != nil {
		slog.Warn("ask answer: archive question inbox rows failed",
			"card_id", util.UUIDToString(card.ID),
			"issue_id", util.UUIDToString(card.IssueID), "error", err)
	}
	// M-500: mirror is now deferred at the top of this function (M-691).
	return &resumeTask, nil
}

// buildDefaultAnswers turns a card's declared default options into the answers
// JSON the answer path stores. It fails closed: a question with no default, or
// a single-choice question with more than one, is not auto-answered.
func buildDefaultAnswers(questions json.RawMessage) (json.RawMessage, error) {
	var qs []struct {
		Multiple bool `json:"multiple"`
		Options  []struct {
			Default bool `json:"default"`
		} `json:"options"`
	}
	if err := json.Unmarshal(questions, &qs); err != nil {
		return nil, err
	}
	if len(qs) == 0 {
		return nil, errors.New("card has no questions")
	}
	answers := make([]askPlanAnswer, len(qs))
	for i, q := range qs {
		selected := make([]int, 0, 1)
		for idx, o := range q.Options {
			if o.Default {
				selected = append(selected, idx)
			}
		}
		if len(selected) == 0 {
			return nil, fmt.Errorf("question %d has no default option", i+1)
		}
		if !q.Multiple && len(selected) > 1 {
			return nil, fmt.Errorf("question %d has more than one default option", i+1)
		}
		answers[i] = askPlanAnswer{Selected: selected}
	}
	return json.Marshal(answers)
}

// postAskPlanResumeCommit runs the post-commit side effects every ask/plan
// resume path shares: broadcast the queued resume and notify enqueue.
func postAskPlanResumeCommit(ctx context.Context, s *TaskService, resumeTask db.AgentTaskQueue) {
	s.broadcastTaskEvent(ctx, protocol.EventTaskQueued, resumeTask)
	s.NotifyTaskEnqueued(ctx, resumeTask)
}

// settleParkedAskPlanTask marks a parked ask/plan task terminal once its
// answer/verdict resume is enqueued (M-928). The parked row keeps its
// evidence kind + ref — the resume task's rerun_of_task_id still resolves
// the session through it — but sweeps now read zero active human waits for
// the issue. Best-effort by design: the answer/verdict already committed, so
// a settle failure is logged, never returned.
func (s *TaskService) settleParkedAskPlanTask(ctx context.Context, parkedID pgtype.UUID) {
	if _, err := s.Queries.SettleParkedAskPlanTask(ctx, parkedID); err != nil {
		slog.Warn("ask/plan resume: settle parked task failed",
			"parked_task_id", util.UUIDToString(parkedID), "error", err)
	}
}

// attachAskPlanHandoffToPendingTask carries an answer/verdict handoff onto the
// already-queued run for the same (issue, agent) — the M-500 path for an
// answer that arrives while a comment trigger or the escalation lead run holds
// the pending slot. Returns (nil, nil) when the pending run drained between
// the enqueue and the attach so the caller retries the resume enqueue.
func (s *TaskService) attachAskPlanHandoffToPendingTask(ctx context.Context, q *db.Queries, issue db.Issue, agentID pgtype.UUID, evidenceKind string, evidenceRefID pgtype.UUID, handoffNote string) (*db.AgentTaskQueue, error) {
	attached, err := q.AttachAskPlanAnswerToPendingTask(ctx, db.AttachAskPlanAnswerToPendingTaskParams{
		HandoffNote:   pgtype.Text{String: handoffNote, Valid: handoffNote != ""},
		EvidenceKind:  pgtype.Text{String: evidenceKind, Valid: true},
		EvidenceRefID: evidenceRefID,
		IssueID:       issue.ID,
		AgentID:       agentID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("attach answer to pending task: %w", err)
	}
	return &attached, nil
}

// mirrorQuestionAnswerToThread records the answer as a system comment on the
// issue (M-500), threaded under the card's trigger comment when there is one.
// The handoff note only reaches the resumed run; this copy survives context
// loss and is visible to every agent and member reading the thread.
func (s *TaskService) mirrorQuestionAnswerToThread(ctx context.Context, card db.AgentQuestionCard, answers json.RawMessage) {
	issue, err := s.Queries.GetIssue(ctx, card.IssueID)
	if err != nil {
		slog.Warn("ask answer mirror: load issue failed",
			"card_id", util.UUIDToString(card.ID), "error", err)
		return
	}
	created, err := s.createAskAnswerMirrorComment(ctx, card, answers)
	if err != nil {
		slog.Warn("ask answer mirror: create system comment failed",
			"card_id", util.UUIDToString(card.ID),
			"issue_id", util.UUIDToString(card.IssueID), "error", err)
		return
	}
	comment := created.Comment()
	actorType, actorID := card.AnsweredByType, util.UUIDToString(card.AnsweredBy)
	if card.AnsweredByType == AnsweredByAutoDefault {
		// No person decided: stay a system fact so no member-filtered
		// subscription mistakes the auto-approval for the Owner's reply.
		actorType, actorID = "system", ""
	}
	if s.Bus != nil {
		s.Bus.Publish(events.Event{
			Type:        protocol.EventCommentCreated,
			WorkspaceID: util.UUIDToString(card.WorkspaceID),
			ActorType:   actorType,
			ActorID:     actorID,
			Payload: map[string]any{
				"comment": map[string]any{
					"id":          util.UUIDToString(comment.ID),
					"issue_id":    util.UUIDToString(comment.IssueID),
					"author_type": comment.AuthorType,
					"author_id":   util.UUIDToString(comment.AuthorID),
					"content":     comment.Content,
					"type":        comment.Type,
					"revision":    comment.Revision,
				},
				"issue_title":    issue.Title,
				"issue_revision": created.IssueRevision,
			},
		})
	}
}

// createAskAnswerMirrorComment writes the mirror with the stored author left as
// system, but installs the answerer as the transaction-local actor so wakeup
// capture attributes the comment.created fact to whoever actually answered.
// Without the settings the mirror is captured as a system fact, and a member-
// filtered subscription ("wait for the Owner's reply") never fires on it —
// the run stalls until someone posts a second comment (M-646 / P-7).
func (s *TaskService) createAskAnswerMirrorComment(ctx context.Context, card db.AgentQuestionCard, answers json.RawMessage) (db.CreateCommentRow, error) {
	params := db.CreateCommentParams{
		ID:          dbid.NewV7(),
		IssueID:     card.IssueID,
		WorkspaceID: card.WorkspaceID,
		AuthorType:  "system",
		AuthorID:    pgtype.UUID{Valid: true},
		Content:     renderAnswerThreadSummary(card, answers),
		Type:        "system",
		ParentID:    card.TriggerCommentID,
	}
	if s.TxStarter == nil {
		return s.Queries.CreateComment(ctx, params)
	}
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return db.CreateCommentRow{}, fmt.Errorf("begin ask answer mirror: %w", err)
	}
	defer tx.Rollback(ctx)
	// An auto-approved answer has no person behind it: leave the platform
	// comment attributed as system, with no borrowed actor.
	if card.AnsweredByType != AnsweredByAutoDefault {
		if _, err = tx.Exec(ctx, `SELECT set_config('multica.actor_type',$1,true),set_config('multica.actor_id',$2,true),set_config('multica.ask_answer_actor','true',true)`, card.AnsweredByType, util.UUIDToString(card.AnsweredBy)); err != nil {
			return db.CreateCommentRow{}, fmt.Errorf("set ask answer mirror actor: %w", err)
		}
	}
	created, err := s.Queries.WithTx(tx).CreateComment(ctx, params)
	if err != nil {
		return db.CreateCommentRow{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return db.CreateCommentRow{}, fmt.Errorf("commit ask answer mirror: %w", err)
	}
	return created, nil
}

// renderAnswerThreadSummary is the one-line-per-question mirror of an answer:
// who decided, which labels (or free text) per question, in question order.
func renderAnswerThreadSummary(card db.AgentQuestionCard, answers json.RawMessage) string {
	var qs []askPlanQuestion
	var as []askPlanAnswer
	_ = json.Unmarshal(card.Questions, &qs)
	_ = json.Unmarshal(answers, &as)
	who := "The Owner"
	switch card.AnsweredByType {
	case AnsweredByAgent:
		who = "The project lead, on the Owner's behalf"
	case AnsweredByAutoDefault:
		who = "The platform, auto-approving the declared defaults (no human answer)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s answered this question card (%s):", who, util.UUIDToString(card.ID))
	for i, q := range qs {
		b.WriteString(fmt.Sprintf("\nQ%d %s = ", i+1, strings.TrimSpace(q.Prompt)))
		parts := make([]string, 0, 2)
		if i < len(as) {
			for _, idx := range as[i].Selected {
				if idx >= 0 && idx < len(q.Options) {
					parts = append(parts, strings.TrimSpace(q.Options[idx].Label))
				}
			}
			if text := strings.TrimSpace(as[i].Text); text != "" {
				parts = append(parts, strconv.Quote(text))
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "(no answer)")
		}
		b.WriteString(strings.Join(parts, ", "))
	}
	return b.String()
}

// SupersedeOpenPlan atomically cancels an abandoned open plan, retires its
// orphaned plan-verdict-parked task (if still blocked), and creates the
// replacement plan.
func (s *TaskService) SupersedeOpenPlan(ctx context.Context, openPlanID, openPlanTaskID pgtype.UUID, createParams db.CreateAgentPlanParams) (db.AgentPlan, error) {
	var created db.AgentPlan
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		if _, err := qtx.CancelAgentPlan(ctx, openPlanID); err != nil {
			return err
		}
		if _, err := qtx.RetireOrphanedPlanTask(ctx, openPlanTaskID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		p, err := qtx.CreateAgentPlan(ctx, createParams)
		if err != nil {
			return err
		}
		created = p
		return nil
	})
	return created, err
}

// ReviewPlan applies one human verdict to an in_review plan and, on every
// verdict, enqueues the resume run. approve additionally renders the plan into
// the issue description (ExpectedRevision optimistic fence) in the same
// transaction as the verdict, so an approval can never record without its
// promotion or vice versa. promotedIssue is the post-promotion issue row on
// approve (nil otherwise) so the handler can publish issue:updated with the
// description_changed flag the activity listener reads.
func (s *TaskService) ReviewPlan(ctx context.Context, planID, workspaceID, reviewedBy pgtype.UUID, planRevision int32, verdict string, comments json.RawMessage, note string) (db.AgentPlan, *db.AgentTaskQueue, *db.Issue, error) {
	var (
		plan     db.AgentPlan
		parked   db.AgentTaskQueue
		issue    db.Issue
		pending  []db.AgentPlanComment
		promoted *db.Issue
	)
	err := s.runInTx(ctx, func(qtx *db.Queries) error {
		current, err := qtx.GetAgentPlan(ctx, planID)
		if err != nil {
			return fmt.Errorf("load plan: %w", err)
		}
		if isFinalPlanStatus(current.Status) {
			return ErrPlanClosed
		}
		if current.Status != "in_review" {
			return ErrPlanNotInReview
		}
		if !current.SubmittedRevision.Valid || current.SubmittedRevision.Int32 != planRevision {
			return ErrPlanStaleRevision
		}

		// M-275: every verdict sends the plan page's pending comments. They are
		// settled here, in the verdict's own transaction, and their bodies ride
		// the flat list agent_plan_review.comments still stores — the Answered
		// view and the S1-A1 Go tests keep their contract.
		pending, err = qtx.ListUndeliveredAgentPlanComments(ctx, planID)
		if err != nil {
			return fmt.Errorf("load pending plan comments: %w", err)
		}
		comments, err = mergeDeliveredPlanComments(comments, pending)
		if err != nil {
			return err
		}
		if verdict == "changes_requested" && !hasReviewComment(comments, note) {
			return ErrPlanNeedsComment
		}
		if len(pending) > 0 {
			ids := make([]pgtype.UUID, 0, len(pending))
			for _, comment := range pending {
				ids = append(ids, comment.ID)
			}
			if err := qtx.DeliverAgentPlanComments(ctx, db.DeliverAgentPlanCommentsParams{
				Ids:     ids,
				Verdict: pgtype.Text{String: verdict, Valid: true},
			}); err != nil {
				return fmt.Errorf("deliver plan comments: %w", err)
			}
		}

		if _, err := qtx.RecordAgentPlanReview(ctx, db.RecordAgentPlanReviewParams{
			ID:           dbid.NewV7(),
			PlanID:       planID,
			PlanRevision: planRevision,
			Verdict:      verdict,
			Comments:     comments,
			Note:         pgtype.Text{String: note, Valid: note != ""},
			ReviewedBy:   reviewedBy,
		}); err != nil {
			return fmt.Errorf("record plan review: %w", err)
		}

		switch verdict {
		case "approve":
			approved, err := qtx.ApproveAgentPlan(ctx, db.ApproveAgentPlanParams{
				ID:         planID,
				ReviewedBy: reviewedBy,
				Revision:   pgtype.Int4{Int32: planRevision, Valid: true},
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPlanStaleRevision
			}
			if err != nil {
				return fmt.Errorf("approve plan: %w", err)
			}
			plan = approved
			if body := renderPlanBody(approved.Sections); body != "" {
				targetIssue, err := qtx.GetIssue(ctx, approved.IssueID)
				if err != nil {
					return fmt.Errorf("load issue for promotion: %w", err)
				}
				// M-902: freeze the Owner's pre-plan text above the rendered
				// plan instead of overwriting it, so the original spec and
				// acceptance criteria stay verifiable after approval. The
				// header check keeps re-approvals from double-nesting the
				// frozen section.
				body = freezeOriginalOwnerSpec(targetIssue.Description.String, body)
				updated, err := qtx.UpdateIssue(ctx, db.UpdateIssueParams{
					ID:               approved.IssueID,
					Description:      pgtype.Text{String: body, Valid: true},
					ExpectedRevision: pgtype.Int8{Int64: targetIssue.Revision, Valid: true},
					AssigneeType:     targetIssue.AssigneeType,
					AssigneeID:       targetIssue.AssigneeID,
					StartDate:        targetIssue.StartDate,
					DueDate:          targetIssue.DueDate,
					ParentIssueID:    targetIssue.ParentIssueID,
					ProjectID:        targetIssue.ProjectID,
					Stage:            targetIssue.Stage,
				})
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrIssueRevisionConflict
				}
				if err != nil {
					return fmt.Errorf("promote plan into issue description: %w", err)
				}
				promoted = &updated
			}
		case "changes_requested":
			changed, err := qtx.RequestAgentPlanChanges(ctx, db.RequestAgentPlanChangesParams{
				ID:       planID,
				Revision: pgtype.Int4{Int32: planRevision, Valid: true},
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPlanStaleRevision
			}
			if err != nil {
				return fmt.Errorf("request plan changes: %w", err)
			}
			plan = changed
		case "cancel":
			cancelled, err := qtx.CancelAgentPlan(ctx, planID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrPlanClosed
			}
			if err != nil {
				return fmt.Errorf("cancel plan: %w", err)
			}
			plan = cancelled
		default:
			return fmt.Errorf("unknown plan verdict %q", verdict)
		}

		parked, err = qtx.GetAgentTask(ctx, plan.TaskID)
		if err != nil {
			return fmt.Errorf("load parked task: %w", err)
		}
		issue, err = qtx.GetIssue(ctx, parked.IssueID)
		if err != nil {
			return fmt.Errorf("load issue: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.AgentPlan{}, nil, nil, err
	}

	// M-423 / M-708: run difficulty property defaults post-commit so a property
	// write failure cannot abort the verdict tx, and refresh promoted so
	// EventIssueUpdated carries the latest issue revision.
	if verdict == "approve" && promoted != nil {
		if derr := ensureDifficultyPropertiesTx(ctx, s.Queries, workspaceID, plan.IssueID); derr != nil {
			slog.Warn("plan approve: difficulty defaults failed",
				"plan_id", util.UUIDToString(planID), "error", derr)
		} else if refreshed, rerr := s.Queries.GetIssue(ctx, plan.IssueID); rerr == nil {
			promoted = &refreshed
		}
	}

	// M-333: the verdict moved the plan out of in_review, so its plan_review
	// inbox rows are stale for every member. Archive them before attempting the
	// post-commit resume enqueue so a resume failure never leaves stale inbox
	// rows behind.
	if err := inbox.ArchiveResolvedAskPlan(ctx, s.Queries, s.Bus,
		util.UUIDToString(plan.WorkspaceID), util.UUIDToString(plan.IssueID),
		[]string{util.UUIDToString(plan.TaskID)}); err != nil {
		slog.Warn("plan verdict: archive plan inbox rows failed",
			"plan_id", util.UUIDToString(plan.ID),
			"issue_id", util.UUIDToString(plan.IssueID), "error", err)
	}

	// M-500 / M-708: enqueue the resume run post-commit on s (preserving
	// s.FeatureFlags for roleRunEnabled) so an ErrDuplicatePendingTask unique
	// violation never aborts the verdict transaction.
	handoff := renderPlanVerdictHandoffWithComments(plan, verdict, comments, note, pending)
	task, err := s.enqueueAskPlanResumeTask(ctx, issue, parked, EvidencePlanVerdict, plan.ID, handoff, reviewedBy, verdict == "changes_requested")
	if errors.Is(err, ErrDuplicatePendingTask) {
		attached, attachErr := s.attachAskPlanHandoffToPendingTask(ctx, s.Queries, issue, parked.AgentID, EvidencePlanVerdict, plan.ID, handoff)
		if attachErr != nil {
			return plan, nil, promoted, attachErr
		}
		if attached == nil {
			retry, retryErr := s.enqueueAskPlanResumeTask(ctx, issue, parked, EvidencePlanVerdict, plan.ID, handoff, reviewedBy, verdict == "changes_requested")
			if retryErr != nil {
				return plan, nil, promoted, retryErr
			}
			task = retry
		} else {
			task = *attached
		}
	} else if err != nil {
		return plan, nil, promoted, err
	}
	postAskPlanResumeCommit(ctx, s, task)
	// M-928: the verdict is committed and the resume (or the pending run
	// carrying the handoff) is enqueued — same settle as the answer path.
	s.settleParkedAskPlanTask(ctx, parked.ID)
	return plan, &task, promoted, nil
}

// enqueueAskPlanResumeTask builds the resume run: a normal issue task for the
// PARKED task's agent, carrying rerun_of_task_id (the claim handler resolves
// prior_session_id from that named source — the only path that can see a
// blocked row's session) and the evidence kind naming the card/plan. It runs
// in the caller's transaction when given a tx-scoped service, or on the pool
// when the answer/verdict already committed (M-500 two-phase).
//
// M-327: the resume inherits the parked task's trigger_comment_id. Without it,
// every resume task was written with trigger_comment_id NULL, so the claim had
// no trigger thread to resolve (daemon.go fills TriggerThreadID from that
// comment, walking to its thread root) and the resumed run posted its reply as
// a NEW top-level comment instead of into the thread that asked the question
// (M-285 quirk, reproduced on opencode2 in M-318). A parked task with no
// trigger comment — an assignment-triggered run — stays NULL, which is right:
// there was no thread to answer in.
func (s *TaskService) enqueueAskPlanResumeTask(ctx context.Context, issue db.Issue, parked db.AgentTaskQueue, evidenceKind string, evidenceRefID pgtype.UUID, handoffNote string, actorUserID pgtype.UUID, wasCorrected bool) (db.AgentTaskQueue, error) {
	agent, err := s.Queries.GetAgent(ctx, parked.AgentID)
	if err != nil {
		return db.AgentTaskQueue{}, fmt.Errorf("load parked agent: %w", err)
	}
	if agent.ArchivedAt.Valid {
		return db.AgentTaskQueue{}, fmt.Errorf("%w: %s", ErrParkedAgentArchived, agent.Name)
	}
	runtimeID := parked.RuntimeID
	tierID := parked.TierID
	tierMemberID := parked.TierMemberID
	tierExplicit := parked.TierExplicit
	modelOverride := parked.ModelOverride
	thinkingLevelOverride := parked.ThinkingLevelOverride
	serviceTierOverride := parked.ServiceTierOverride

	// M-708: Role / runtimeless tiered agents have agent.RuntimeID = NULL while
	// the parked task carries the resolved runtime_id + tier_id + tier_member_id.
	// Prefer parked.RuntimeID when valid (and tier_id is present when ClaimAgentTask
	// requires it); otherwise fall back to agent.RuntimeID or tier resolution.
	needsResolve := !runtimeID.Valid || (!agent.RuntimeID.Valid && !tierID.Valid)
	if needsResolve {
		if agent.UseTiers || roleRunEnabled(ctx, s, agent) {
			override := TierTriggerOverride{
				TierID: parked.TierID,
				Model:  parked.ModelOverride.String,
			}
			res, _, _, resErr := s.applyTierResolutionWithOverride(ctx, agent, issue.ID, issue.Properties, override, actorUserID)
			if resErr != nil {
				return db.AgentTaskQueue{}, fmt.Errorf("%w: %v", ErrParkedAgentNoRuntime, resErr)
			}
			if res.runtimeID.Valid {
				runtimeID = res.runtimeID
			}
			if res.tierID.Valid {
				tierID = res.tierID
			}
			if res.memberID.Valid {
				tierMemberID = res.memberID
			}
			if res.modelOverride.Valid {
				modelOverride = res.modelOverride
			}
			if res.thinkingLevel.Valid {
				thinkingLevelOverride = res.thinkingLevel
			}
			if res.serviceTier.Valid {
				serviceTierOverride = res.serviceTier
			}
		} else if !runtimeID.Valid && agent.RuntimeID.Valid {
			runtimeID = agent.RuntimeID
		}
	}
	if !runtimeID.Valid {
		return db.AgentTaskQueue{}, fmt.Errorf("%w: %s", ErrParkedAgentNoRuntime, agent.Name)
	}
	attr := s.attributionForIssueTask(ctx, issue, pgtype.UUID{}, attribution.SourceCommentSource, actorUserID)
	attr, err = s.applyAttributionFallback(ctx, attr, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	overlay, err := s.buildRuntimeMCPOverlay(ctx, attr.UserID, agent)
	if err != nil {
		return db.AgentTaskQueue{}, err
	}
	attrSource, attrDelegatedFrom, _, _ := attributionCreateParams(ctx, attr)
	// M-1014: the resume replays the parked run's own session, so when that
	// session is still inside its resume window on the parked route it is a
	// warm resume (resume_concurrency burst + cache-preserving wait).
	warmResume, warmWait := s.parkedResumeWarmFlags(ctx, agent, issue, parked, runtimeID, tierID, tierMemberID, modelOverride.String)
	task, err := s.Queries.CreateAgentTask(ctx, db.CreateAgentTaskParams{
		ID:        dbid.NewV7(),
		AgentID:   parked.AgentID,
		RuntimeID: runtimeID,
		// M-351: a parked resume replays the parked run's own session, so it
		// inherits the parked row's tier stamp instead of re-resolving.
		// Tier change mid-conversation starts a fresh provider session.
		ModelOverride:         modelOverride,
		ThinkingLevelOverride: thinkingLevelOverride,
		ServiceTierOverride:   serviceTierOverride,
		TierID:                tierID,
		TierMemberID:          tierMemberID,
		TierExplicit:          pgtype.Bool{Bool: tierExplicit, Valid: tierExplicit},
		IssueID:               parked.IssueID,
		Priority:              priorityToInt(issue.Priority),
		HandoffNote:           pgtype.Text{String: handoffNote, Valid: handoffNote != ""},
		// forceFreshSession stays false: the whole point is resuming the parked
		// session through the named rerun source.
		OriginatorUserID:  attr.UserID,
		AccountableUserID: attr.AccountableUserID,
		RuleVersionID:     attr.RuleVersionID,
		RerunOfTaskID:     parked.ID,
		// M-604: a changes_requested verdict sends the plan back for rework —
		// the resume run is a correction. Approve/cancel/answer resumes are not.
		WasCorrected:         pgtype.Bool{Bool: wasCorrected, Valid: wasCorrected},
		IsWarmResume:         pgtype.Bool{Bool: warmResume, Valid: warmResume},
		WarmWaitUntil:        warmWait,
		TriggerCommentID:     parked.TriggerCommentID,
		RuntimeMcpOverlay:    overlay.Overlay,
		RuntimeConnectedApps: overlay.ConnectedApps,
		OriginatorSource:     attrSource,
		DelegatedFromTaskID:  attrDelegatedFrom,
		TriggerEvidenceKind:  pgtype.Text{String: evidenceKind, Valid: true},
		TriggerEvidenceRefID: evidenceRefID,
		HeadSha:              headShaText(s.ResolveIssueReviewSHA(ctx, issue.ID)),
	})
	if err != nil {
		if isDuplicatePendingTaskErr(err) {
			return db.AgentTaskQueue{}, ErrDuplicatePendingTask
		}
		return db.AgentTaskQueue{}, fmt.Errorf("create resume task: %w", err)
	}
	if task.TierID.Valid {
		s.stampTierBinding(ctx, task, TierTriggerOverride{})
	}
	slog.Info("ask/plan resume task enqueued",
		"task_id", util.UUIDToString(task.ID),
		"parked_task_id", util.UUIDToString(parked.ID),
		"evidence_kind", evidenceKind,
	)
	return task, nil
}

func isFinalPlanStatus(status string) bool {
	return status == "approved" || status == "cancelled"
}

func hasReviewComment(comments json.RawMessage, note string) bool {
	if strings.TrimSpace(note) != "" {
		return true
	}
	var list []string
	if err := json.Unmarshal(comments, &list); err != nil {
		return false
	}
	for _, c := range list {
		if strings.TrimSpace(c) != "" {
			return true
		}
	}
	return false
}

// frozenOwnerSpecHeader marks the immutable Owner-authored section that
// plan approval preserves above the rendered plan (M-902).
const frozenOwnerSpecHeader = "## Original Owner Spec / AC"

// frozenOwnerSpecEndMarker delimits the end of the frozen Owner spec block so
// a subsequent plan approval can extract it verbatim instead of dropping it
// (M-902).
const frozenOwnerSpecEndMarker = "<!-- m902:end-frozen-spec -->"

// freezeOriginalOwnerSpec preserves the issue's pre-plan Owner description
// above the rendered plan body. An empty prior description adds nothing. When
// the prior description already carries a frozen section (re-approval), the
// frozen block (header..end marker) is extracted and prepended to the new
// plan body so the original spec survives with the new plan swapped in,
// instead of being overwritten.
func freezeOriginalOwnerSpec(priorDescription, planBody string) string {
	prior := strings.TrimSpace(priorDescription)
	if prior == "" {
		return planBody
	}
	if i := strings.Index(prior, frozenOwnerSpecHeader); i >= 0 {
		block := prior[i:]
		if j := strings.Index(block, frozenOwnerSpecEndMarker); j >= 0 {
			block = strings.TrimSpace(block[:j+len(frozenOwnerSpecEndMarker)])
			return block + "\n\n" + planBody
		}
		// Legacy (pre-marker) layout: split the frozen spec from the trailing
		// rendered plan at the first "\n\n## " heading that follows the header.
		if j := strings.Index(block[len(frozenOwnerSpecHeader):], "\n\n## "); j >= 0 {
			j += len(frozenOwnerSpecHeader)
			block = strings.TrimSpace(block[:j])
			return block + "\n\n" + frozenOwnerSpecEndMarker + "\n\n" + planBody
		}
		// No trailing plan detected: treat the whole prior as the frozen block.
		return strings.TrimSpace(block) + "\n\n" + frozenOwnerSpecEndMarker + "\n\n" + planBody
	}
	return frozenOwnerSpecHeader + "\n\n" + prior + "\n\n" + frozenOwnerSpecEndMarker + "\n\n" + planBody
}

// renderPlanBody is the port of team-room's renderPlanBody (ledger.ts
// @ fefa9c3): each non-empty section as "## heading\n\nbody", sections joined
// by blank lines, empty sections skipped, empty body → "" (never promoted).
func renderPlanBody(sectionsJSON json.RawMessage) string {
	var sections []planSection
	if err := json.Unmarshal(sectionsJSON, &sections); err != nil {
		return ""
	}
	var parts []string
	for _, s := range sections {
		heading := strings.TrimSpace(s.Heading)
		body := strings.TrimSpace(s.Markdown)
		if heading == "" && body == "" {
			continue
		}
		if heading == "" {
			parts = append(parts, body)
			continue
		}
		parts = append(parts, fmt.Sprintf("## %s\n\n%s", heading, body))
	}
	return strings.Join(parts, "\n\n")
}

type planSection struct {
	SectionID string `json:"sectionId"`
	Heading   string `json:"heading"`
	Markdown  string `json:"markdown"`
}

// renderQuestionAnswerHandoff is what the resumed run reads: the member's
// answers, one line per question, in question order (the port of team-room's
// decisionAnswersText — labels plus quoted free text). byAgent is non-empty
// when the project lead answered on the Owner's behalf (M-332): the run is told
// who decided, so it can weigh a lead's call differently from the Owner's own.
func renderQuestionAnswerHandoff(card db.AgentQuestionCard, answers json.RawMessage, byAgent string) string {
	var qs []askPlanQuestion
	var as []askPlanAnswer
	_ = json.Unmarshal(card.Questions, &qs)
	_ = json.Unmarshal(answers, &as)
	var b strings.Builder
	switch {
	case card.AnsweredByType == AnsweredByAutoDefault:
		b.WriteString("No human answer arrived before this card's deadline, so the platform auto-approved the defaults you declared for it. This run resumes the session that asked the question; continue with the answers below and note in your result that they were auto-approved defaults, not a human decision.\n\n")
	case strings.TrimSpace(byAgent) != "":
		fmt.Fprintf(&b, "Your question was answered by %s, the project lead, on the Owner's behalf: the Owner did not answer it directly. This run resumes the session that asked it; treat the answers below as the decision to continue with, and say in your result that the lead decided it on the Owner's behalf.\n\n", strings.TrimSpace(byAgent))
	default:
		b.WriteString("Your question was answered by a human. This run resumes the session that asked it; treat the answers below as the human's reply and continue the task accordingly.\n\n")
	}
	if card.Context.Valid && strings.TrimSpace(card.Context.String) != "" {
		b.WriteString("Context you provided: ")
		b.WriteString(strings.TrimSpace(card.Context.String))
		b.WriteString("\n\n")
	}
	for i, q := range qs {
		fmt.Fprintf(&b, "Q%d: %s\n", i+1, strings.TrimSpace(q.Prompt))
		if i < len(as) {
			a := as[i]
			for _, idx := range a.Selected {
				if idx >= 0 && idx < len(q.Options) {
					fmt.Fprintf(&b, "  - %s\n", strings.TrimSpace(q.Options[idx].Label))
				}
			}
			if text := strings.TrimSpace(a.Text); text != "" {
				fmt.Fprintf(&b, "  Answer text: %s\n", text)
			}
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// mergeDeliveredPlanComments folds the plan page's pending comment bodies into
// the verdict's flat comment list, so agent_plan_review.comments keeps meaning
// "what the human sent" for callers on either shape. The request's own list
// stays first: it is the legacy note box, and a body already present is not
// written twice.
func mergeDeliveredPlanComments(comments json.RawMessage, pending []db.AgentPlanComment) (json.RawMessage, error) {
	var list []string
	if len(comments) > 0 {
		_ = json.Unmarshal(comments, &list)
	}
	seen := make(map[string]bool, len(list))
	for _, c := range list {
		seen[strings.TrimSpace(c)] = true
	}
	for _, comment := range pending {
		body := strings.TrimSpace(comment.Body)
		if body == "" || seen[body] {
			continue
		}
		seen[body] = true
		list = append(list, body)
	}
	if list == nil {
		list = []string{}
	}
	merged, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("encode plan comments: %w", err)
	}
	return merged, nil
}

// renderPlanVerdictHandoff is the resumed run's instruction for a plan verdict.
//
// M-275: the plan page's comments carry an anchor, so they are rendered the way
// the human wrote them — the section heading, the quoted passage, the body, and
// its replies indented under the root — instead of a flat bullet list.
// renderPlanVerdictHandoff is the flat-list form every pre-M-275 caller and
// test still uses: no anchored comments to render.
func renderPlanVerdictHandoff(plan db.AgentPlan, verdict string, comments json.RawMessage, note string) string {
	return renderPlanVerdictHandoffWithComments(plan, verdict, comments, note, nil)
}

func renderPlanVerdictHandoffWithComments(plan db.AgentPlan, verdict string, comments json.RawMessage, note string, planComments []db.AgentPlanComment) string {
	var b strings.Builder
	revision := int32(0)
	if plan.SubmittedRevision.Valid {
		revision = plan.SubmittedRevision.Int32
	}
	switch verdict {
	case "approve":
		fmt.Fprintf(&b, "Your plan %q (revision %d) was APPROVED by a human. The plan has been written into the issue description — go ahead with it.\n", plan.Title, revision)
	case "changes_requested":
		fmt.Fprintf(&b, "Your plan %q (revision %d) was sent back with CHANGES REQUESTED. Read the comments below, revise the plan sections, and submit it again.\n", plan.Title, revision)
	case "cancel":
		fmt.Fprintf(&b, "Your plan %q was CANCELLED by a human. Do not act on it; stop planning and await further instruction.\n", plan.Title)
	}
	if block := renderPlanComments(plan, planComments); block != "" {
		b.WriteString("\n")
		b.WriteString(block)
		b.WriteString("\n")
	}
	var list []string
	_ = json.Unmarshal(comments, &list)
	// The verdict's own note box list, minus the bodies already rendered above
	// with their anchors.
	anchored := make(map[string]bool, len(planComments))
	for _, comment := range planComments {
		anchored[strings.TrimSpace(comment.Body)] = true
	}
	var flat []string
	for _, c := range list {
		if t := strings.TrimSpace(c); t != "" && !anchored[t] {
			flat = append(flat, t)
		}
	}
	if len(flat) > 0 {
		b.WriteString("\nAlso noted:\n")
		for _, c := range flat {
			fmt.Fprintf(&b, "  - %s\n", c)
		}
	}
	if t := strings.TrimSpace(note); t != "" {
		fmt.Fprintf(&b, "\nNote: %s\n", t)
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderPlanComments writes the plan page's threads: each root under its
// section heading and quoted passage, its replies indented beneath it. A
// comment whose section no longer exists keeps its quote and says so, which is
// the same fallback the plan page renders (M-275 risk a).
func renderPlanComments(plan db.AgentPlan, comments []db.AgentPlanComment) string {
	if len(comments) == 0 {
		return ""
	}
	headings := make(map[string]string)
	var sections []planSection
	if err := json.Unmarshal(plan.Sections, &sections); err == nil {
		for _, section := range sections {
			headings[section.SectionID] = section.Heading
		}
	}
	roots := make(map[pgtype.UUID]bool, len(comments))
	for _, comment := range comments {
		if !comment.ParentCommentID.Valid {
			roots[comment.ID] = true
		}
	}
	var b strings.Builder
	for _, comment := range comments {
		body := strings.TrimSpace(comment.Body)
		if body == "" {
			continue
		}
		reply := comment.ParentCommentID.Valid
		if !reply {
			switch {
			case comment.SectionID == "":
				b.WriteString("### General\n")
			case headings[comment.SectionID] != "":
				fmt.Fprintf(&b, "### %s\n", headings[comment.SectionID])
			default:
				fmt.Fprintf(&b, "### (section %s, since rewritten)\n", comment.SectionID)
			}
			if quote := strings.TrimSpace(comment.Quote); quote != "" {
				fmt.Fprintf(&b, "> %s\n", quote)
			}
			fmt.Fprintf(&b, "%s\n", body)
			continue
		}
		if !roots[comment.ParentCommentID] {
			// A reply whose root is outside this batch (already delivered): keep
			// its text rather than dropping it.
			fmt.Fprintf(&b, "  - reply: %s\n", body)
			continue
		}
		fmt.Fprintf(&b, "  - reply: %s\n", body)
	}
	return strings.TrimRight(b.String(), "\n")
}

// askPlanQuestion / askPlanAnswer mirror the tool contract's JSON shapes.
type askPlanQuestion struct {
	Prompt  string          `json:"prompt"`
	Options []askPlanOption `json:"options"`
}

type askPlanOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

type askPlanAnswer struct {
	Selected []int  `json:"selected"`
	Text     string `json:"text"`
}
