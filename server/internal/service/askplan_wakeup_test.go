package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// M-646: an ask answer is mirrored as a system comment, but the wakeup fact
// must carry the answerer. A subscription waiting for the Owner's reply used
// to miss it entirely and only fired after a second, ordinary comment.

type askMirrorCapture struct{ event *events.Event }

// askAnswerFixture wires a parked task and an open card for that task on the
// wakeup fixture's issue, and captures the mirror's comment.created event.
func askAnswerFixture(t *testing.T) (principalFixture, *IssueWakeupService, pgtype.UUID, string, string, *askMirrorCapture) {
	t.Helper()
	f, wakeSvc, issue, agent := wakeFixture(t)
	f.Cleanup(t, "DELETE FROM agent_question_card WHERE issue_id=$1", issue)

	var runtimeID string
	f.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id=$1`, agent).Scan(&runtimeID)
	task := f.Insert(t, "agent_task_queue", testutil.Cols{
		"issue_id":    util.UUIDToString(issue),
		"agent_id":    agent,
		"runtime_id":  runtimeID,
		"status":      "blocked",
		"wait_reason": WaitReasonAskPlan,
	})
	card := f.Insert(t, "agent_question_card", testutil.Cols{
		"workspace_id": f.WorkspaceID,
		"issue_id":     util.UUIDToString(issue),
		"task_id":      task,
		"agent_id":     agent,
		"questions":    `[{"prompt":"Pick a day","options":[{"label":"Thursday"},{"label":"Friday"}]}]`,
	})

	capture := &askMirrorCapture{}
	f.svc.TaskSvc.Bus.Subscribe(protocol.EventCommentCreated, func(e events.Event) {
		copy := e
		capture.event = &copy
	})
	return f, wakeSvc, issue, agent, card, capture
}

func answerAskCard(t *testing.T, f principalFixture, issue pgtype.UUID, card, actor, answererType string) {
	t.Helper()
	answers := json.RawMessage(`[{"selected":[0],"text":""}]`)
	answered, _, err := f.svc.TaskSvc.AnswerQuestionCard(context.Background(),
		parseTestUUID(t, card), issue, parseTestUUID(t, actor), answererType, answers)
	if err != nil {
		t.Fatalf("AnswerQuestionCard: %v", err)
	}
	if answered.Status != "answered" || answered.AnsweredByType != answererType {
		t.Fatalf("card = %q/%q, want answered/%s", answered.Status, answered.AnsweredByType, answererType)
	}
}

func assertSystemMirror(t *testing.T, f principalFixture, issue pgtype.UUID) {
	t.Helper()
	var authorType string
	var authorID pgtype.UUID
	f.QueryRow(t, `SELECT author_type, author_id FROM comment WHERE issue_id=$1 AND content LIKE '%answered this question card%'`,
		util.UUIDToString(issue)).Scan(&authorType, &authorID)
	if authorType != "system" || authorID.Valid && util.UUIDToString(authorID) != util.UUIDToString(pgtype.UUID{Valid: true}) {
		t.Fatalf("mirror author = %q/%q, want the unchanged system authorship", authorType, util.UUIDToString(authorID))
	}
}

func TestAskAnswerFiresMemberFilteredWakeup(t *testing.T) {
	f, wakeSvc, issue, _, card, capture := askAnswerFixture(t)
	// A separate target agent keeps this wakeup's run distinct from the answer's
	// own resume run, so the assertion measures the wakeup firing itself.
	waker := f.privateAgentOwnedBy(t, f.UserID, "ask-waker")
	w := wakeCreate(t, f, wakeSvc, issue, WakeupInput{
		AgentID: waker, Kind: "event", EventTypes: []string{"comment.created"},
		FilterActorType: "member", FilterActorID: f.UserID,
		Instruction: "continue after the Owner's answer",
	})
	answerAskCard(t, f, issue, card, f.UserID, AnsweredByMember)

	if capture.event == nil || capture.event.ActorType != "member" || capture.event.ActorID != f.UserID {
		t.Fatalf("mirror event actor = %+v, want member/%s", capture.event, f.UserID)
	}
	assertSystemMirror(t, f, issue)
	wakeDispatch(t, wakeSvc, w)
	if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1`, util.UUIDToString(w.ID)); got != 1 {
		t.Fatalf("member-filtered wakeup runs = %d, want 1", got)
	}
}

// A lead's answer is the lead's own action: it resumes its run, but it must not
// also fire a subscription that is waiting for the Owner (member) to reply.
func TestAskAnswerByAgentDoesNotWakeAnsweringAgent(t *testing.T) {
	f, wakeSvc, issue, agent, card, capture := askAnswerFixture(t)
	waker := f.privateAgentOwnedBy(t, f.UserID, "ask-waker")
	w := wakeCreate(t, f, wakeSvc, issue, WakeupInput{
		AgentID: waker, Kind: "event", EventTypes: []string{"comment.created"},
		FilterActorType: "member", FilterActorID: f.UserID,
		Instruction: "continue after the Owner's answer",
	})
	answerAskCard(t, f, issue, card, agent, AnsweredByAgent)

	if capture.event == nil || capture.event.ActorType != "agent" || capture.event.ActorID != agent {
		t.Fatalf("mirror event actor = %+v, want agent/%s", capture.event, agent)
	}
	assertSystemMirror(t, f, issue)
	wakeDispatch(t, wakeSvc, w)
	if got := f.Count(t, `SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1`, util.UUIDToString(w.ID)); got != 0 {
		t.Fatalf("agent's answer matched a member-filtered wakeup: %d receipts", got)
	}
	if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1`, util.UUIDToString(w.ID)); got != 0 {
		t.Fatalf("agent's own answer started an extra run: %d wakeup runs", got)
	}
}

// M-691: the answer CAS commits before the resume enqueue, so a resume failure
// must not take the thread record with it. Archiving the parked agent makes the
// resume enqueue return ErrParkedAgentArchived; the answer still needs exactly
// one system mirror and the member-filtered wakeup that mirror fires.
func TestAskAnswerMirrorsWhenResumeEnqueueFails(t *testing.T) {
	f, wakeSvc, issue, agent, card, capture := askAnswerFixture(t)
	waker := f.privateAgentOwnedBy(t, f.UserID, "ask-waker")
	w := wakeCreate(t, f, wakeSvc, issue, WakeupInput{
		AgentID: waker, Kind: "event", EventTypes: []string{"comment.created"},
		FilterActorType: "member", FilterActorID: f.UserID,
		Instruction: "continue after the Owner's answer",
	})
	f.Exec(t, `UPDATE agent SET archived_at=now() WHERE id=$1`, agent)

	answers := json.RawMessage(`[{"selected":[0],"text":""}]`)
	_, resume, err := f.svc.TaskSvc.AnswerQuestionCard(context.Background(),
		parseTestUUID(t, card), issue, parseTestUUID(t, f.UserID), AnsweredByMember, answers)
	if !errors.Is(err, ErrParkedAgentArchived) {
		t.Fatalf("AnswerQuestionCard error = %v, want ErrParkedAgentArchived", err)
	}
	if resume != nil {
		t.Fatalf("resume task = %+v, want none after a failed enqueue", resume)
	}

	if got := f.Count(t, `SELECT count(*) FROM comment WHERE issue_id=$1 AND content LIKE '%answered this question card%'`,
		util.UUIDToString(issue)); got != 1 {
		t.Fatalf("system mirrors = %d, want exactly 1", got)
	}
	assertSystemMirror(t, f, issue)
	if capture.event == nil || capture.event.ActorType != "member" || capture.event.ActorID != f.UserID {
		t.Fatalf("mirror event actor = %+v, want member/%s", capture.event, f.UserID)
	}
	wakeDispatch(t, wakeSvc, w)
	if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1`, util.UUIDToString(w.ID)); got != 1 {
		t.Fatalf("member-filtered wakeup runs = %d, want 1", got)
	}
}
