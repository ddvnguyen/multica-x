package handler

// S1-A1 (M-118): DB-backed integration tests for the ask/plan flows. These
// exercise the real handlers, transactions and resume enqueue against the
// database — the acceptance criteria for the card (green tests + migration).

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type askPlanFixture struct {
	runtimeID string
	agentID   string
	issueID   string
	taskID    string
}

// newAskPlanFixture builds a running issue task plus a workspace member. The
// issue starts in a planning status so the plan gate passes by default; tests
// that want a non-planning issue update it themselves.
func newAskPlanFixture(t *testing.T) askPlanFixture {
	t.Helper()
	return newAskPlanFixtureWithDaemon(t, "park-daemon", "AskPlan Agent")
}

// newAskPlanFixtureWithDaemon is newAskPlanFixture under a named daemon and
// agent, for tests that need two parked runs in one workspace: runtimes are
// unique per (workspace, daemon_id, provider) and agents per (workspace, name),
// so two fixtures cannot share either.
func newAskPlanFixtureWithDaemon(t *testing.T, daemonID, agentName string) askPlanFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	runtimeID := dbfx.Runtime(t, "askplan-runtime", testutil.Cols{"provider": "claude", "status": "online", "daemon_id": daemonID})
	agentID := dbfx.Agent(t, agentName, runtimeID)
	issueID := dbfx.Issue(t, "askplan issue", testutil.Cols{"status": "planing_2", "assignee_type": "agent", "assignee_id": agentID})
	taskID := dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":   issueID,
		"runtime_id": runtimeID,
		"status":     "running",
	})
	dbfx.Cleanup(t, `DELETE FROM agent_question_card WHERE task_id = $1`, taskID)
	// Plan review threads and section history reference the plan, so they go
	// first (cleanups run last-registered-first).
	dbfx.Cleanup(t, `DELETE FROM agent_plan_comment WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan_section_version WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan_review WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM inbox_item WHERE issue_id = $1 AND type IN ('agent_question','plan_review')`, issueID)
	return askPlanFixture{runtimeID: runtimeID, agentID: agentID, issueID: issueID, taskID: taskID}
}

// agentAskRequest builds a task-token-shaped request: the X-Task-ID header is
// what the auth middleware stamps for a mat_ token, and the handlers key their
// identity off it.
func agentAskRequest(t *testing.T, f askPlanFixture, method, path string, body any) *http.Request {
	t.Helper()
	req := newRequest(method, path, body)
	req.Header.Set("X-Task-ID", f.taskID)
	req.Header.Set("X-Agent-ID", f.agentID)
	req.Header.Set("X-Actor-Source", "task_token")
	return withURLParams(req, "id", testWorkspaceID, "taskId", f.taskID)
}

func validAskBody() map[string]any {
	return map[string]any{
		"context": "We are choosing a release lane.",
		"questions": []map[string]any{
			{"prompt": "Which release day?", "options": []map[string]string{{"label": "Thursday"}, {"label": "Friday"}}},
		},
	}
}

// agentPlanRequest builds a task-token request for the plan routes, which key
// off the planId URL param (not taskId).
func agentPlanRequest(t *testing.T, f askPlanFixture, method, path, planID string, body any) *http.Request {
	t.Helper()
	req := newRequest(method, path, body)
	req.Header.Set("X-Task-ID", f.taskID)
	req.Header.Set("X-Agent-ID", f.agentID)
	req.Header.Set("X-Actor-Source", "task_token")
	return withURLParams(req, "id", testWorkspaceID, "planId", planID)
}

func TestSubmitAskParksTaskAndCreatesCard(t *testing.T) {
	f := newAskPlanFixture(t)
	var resp askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&resp)

	if resp.CardID == "" || resp.Status != "awaiting_human" {
		t.Fatalf("ask response = %#v", resp)
	}
	// The task must now be parked.
	if status := dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id=$1 AND status='blocked'`, f.taskID); status != 1 {
		t.Fatalf("task not parked as blocked")
	}
	// The card must be open with the questions stored.
	var cardCount int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_question_card WHERE id=$1 AND status='open'`, resp.CardID).Scan(&cardCount)
	if cardCount != 1 {
		t.Fatalf("question card not open")
	}
	// The task must point at the card via its evidence kind/ref.
	var kind string
	var refID string
	dbfx.QueryRow(t, `SELECT trigger_evidence_kind, trigger_evidence_ref_id::text FROM agent_task_queue WHERE id=$1`, f.taskID).Scan(&kind, &refID)
	if kind != "question_answer" || refID != resp.CardID {
		t.Fatalf("task evidence = kind %q ref %q, want question_answer / card", kind, refID)
	}
	// An inbox item must exist for the member.
	if n := dbfx.Count(t, `SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND type='agent_question'`, f.issueID); n == 0 {
		t.Fatalf("no agent_question inbox item was delivered")
	}
}

// M-833: an auto_approve ask created without an explicit deadline must leave
// timeout_seconds NULL. A frozen value would be treated by the sweeper as a
// card override and disable the presence-aware ladder for every real card.
func TestSubmitAskAutoApproveLeavesDeadlineToPresenceLadder(t *testing.T) {
	f := newAskPlanFixture(t)
	body := validAskBody()
	body["timeout_action"] = "auto_approve"
	body["questions"] = []map[string]any{{
		"prompt":  "Which release day?",
		"options": []map[string]any{{"label": "Thursday", "default": true}, {"label": "Friday"}},
	}}
	var resp askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", body),
	).Want(http.StatusAccepted).JSON(&resp)

	var action string
	var seconds pgtype.Int4
	dbfx.QueryRow(t, `SELECT timeout_action, timeout_seconds FROM agent_question_card WHERE id=$1`, resp.CardID).Scan(&action, &seconds)
	if action != "auto_approve" {
		t.Fatalf("timeout_action = %q, want auto_approve", action)
	}
	if seconds.Valid {
		t.Fatalf("timeout_seconds = %d, want NULL so the presence ladder runs", seconds.Int32)
	}
	// No fixed deadline means no truthful auto_approve_at to advertise.
	card, err := testHandler.Queries.GetAgentQuestionCard(t.Context(), parseUUID(resp.CardID))
	if err != nil {
		t.Fatalf("read card: %v", err)
	}
	if got := cardToResponse(card).AutoApproveAt; got != nil {
		t.Fatalf("auto_approve_at = %q, want unset for a presence-resolved deadline", *got)
	}
}

// M-833: an explicit caller deadline remains a card override (and the UI can
// show that fixed timestamp).
func TestSubmitAskAutoApproveKeepsExplicitDeadline(t *testing.T) {
	f := newAskPlanFixture(t)
	body := validAskBody()
	body["timeout_action"] = "auto_approve"
	body["timeout_seconds"] = 420
	body["questions"] = []map[string]any{{
		"prompt":  "Which release day?",
		"options": []map[string]any{{"label": "Thursday", "default": true}, {"label": "Friday"}},
	}}
	var resp askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", body),
	).Want(http.StatusAccepted).JSON(&resp)

	var seconds pgtype.Int4
	dbfx.QueryRow(t, `SELECT timeout_seconds FROM agent_question_card WHERE id=$1`, resp.CardID).Scan(&seconds)
	if !seconds.Valid || seconds.Int32 != 420 {
		t.Fatalf("timeout_seconds = %+v, want 420", seconds)
	}
}

// M-709: the edge refuses an auto_approve card whose question declares no
// default, before anything is created or parked.
func TestSubmitAskAutoApproveRequiresDefault(t *testing.T) {
	f := newAskPlanFixture(t)
	body := validAskBody()
	body["timeout_action"] = "auto_approve"
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", body),
	).Want(http.StatusBadRequest)
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_question_card WHERE task_id=$1`, f.taskID); n != 0 {
		t.Fatalf("cards created = %d, want 0 after a rejected ask", n)
	}
}

func TestAnswerQuestionCardEnqueuesResumeTask(t *testing.T) {
	f := newAskPlanFixture(t)
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)

	// Human answers the open card.
	answerReq := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/question-cards/"+ask.CardID+"/answer", map[string]any{
		"answers": []map[string]any{{"selected": []int{0}}},
	})
	answerReq.Header.Set("X-Actor-Source", "") // human credential, not a task token
	var answerResp map[string]any
	testutil.Call(t, testHandler.AnswerQuestionCard,
		withURLParams(answerReq, "id", testWorkspaceID, "cardId", ask.CardID),
	).Want(http.StatusOK).JSON(&answerResp)

	// The card must be answered.
	var status string
	dbfx.QueryRow(t, `SELECT status FROM agent_question_card WHERE id=$1`, ask.CardID).Scan(&status)
	if status != "answered" {
		t.Fatalf("card status = %q, want answered", status)
	}
	// A resume task must exist, pointing at the parked task via rerun lineage
	// and carrying the answer evidence kind.
	resumeID, _ := answerResp["resume_task"].(string)
	if resumeID == "" {
		t.Fatalf("no resume task in answer response: %#v", answerResp)
	}
	var rerunOf, kind string
	dbfx.QueryRow(t, `SELECT rerun_of_task_id::text, trigger_evidence_kind FROM agent_task_queue WHERE id=$1`, resumeID).Scan(&rerunOf, &kind)
	if rerunOf != f.taskID {
		t.Fatalf("resume task rerun_of = %q, want parked task %q", rerunOf, f.taskID)
	}
	if kind != "question_answer" {
		t.Fatalf("resume task evidence kind = %q, want question_answer", kind)
	}
	// A second answer must be refused (single-answer rule).
	secondReq := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/question-cards/"+ask.CardID+"/answer", map[string]any{
		"answers": []map[string]any{{"selected": []int{1}}},
	})
	testutil.Call(t, testHandler.AnswerQuestionCard,
		withURLParams(secondReq, "id", testWorkspaceID, "cardId", ask.CardID),
	).Want(http.StatusConflict)
}

// answerWithAsk parks f's running task behind an ask card (option 0) and
// returns the resume task the answer enqueued.
func answerWithAsk(t *testing.T, f askPlanFixture) string {
	t.Helper()
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)
	var answerResp map[string]any
	testutil.Call(t, testHandler.AnswerQuestionCard,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/question-cards/"+ask.CardID+"/answer",
			map[string]any{"answers": []map[string]any{{"selected": []int{0}}}}),
			"id", testWorkspaceID, "cardId", ask.CardID),
	).Want(http.StatusOK).JSON(&answerResp)
	resumeID, _ := answerResp["resume_task"].(string)
	if resumeID == "" {
		t.Fatalf("no resume task in answer response: %#v", answerResp)
	}
	return resumeID
}

// M-327 (the M-285 quirk): the resumed run must answer in the thread that
// asked the question. The claim handler derives trigger_thread_id — and the
// reply target — from the task's trigger_comment_id (daemon.go), so a resume
// task written without one leaves the daemon with no thread to answer in and
// the reply lands as a new top-level comment. The parked task's trigger must
// be carried onto the resume.
func TestAskResumeTaskInheritsTriggerComment(t *testing.T) {
	t.Run("comment-triggered park carries the trigger", func(t *testing.T) {
		f := newAskPlanFixture(t)
		triggerID := dbfx.Comment(t, f.issueID, "please decide the release day")
		dbfx.Exec(t, `UPDATE agent_task_queue SET trigger_comment_id=$2 WHERE id=$1`, f.taskID, triggerID)

		resumeID := answerWithAsk(t, f)
		var inherited string
		dbfx.QueryRow(t, `SELECT coalesce(trigger_comment_id::text, '') FROM agent_task_queue WHERE id=$1`, resumeID).Scan(&inherited)
		if inherited != triggerID {
			t.Fatalf("resume task trigger_comment_id = %q, want the parked task's %q", inherited, triggerID)
		}
	})

	t.Run("assignment-triggered park stays null", func(t *testing.T) {
		f := newAskPlanFixture(t)
		resumeID := answerWithAsk(t, f)
		var inherited string
		dbfx.QueryRow(t, `SELECT coalesce(trigger_comment_id::text, '') FROM agent_task_queue WHERE id=$1`, resumeID).Scan(&inherited)
		if inherited != "" {
			t.Fatalf("resume task trigger_comment_id = %q, want empty: the parked run had no trigger comment", inherited)
		}
	})
}

// taskTokenRequestWithoutPathTask builds the request the router actually
// produces for the plan routes that carry no taskId segment
// (PUT /plans/{planId}/sections, POST /plans/{planId}/submit): the token's own
// task is the only identity in play.
func taskTokenRequestWithoutPathTask(t *testing.T, f askPlanFixture, method, path string, body any) *http.Request {
	t.Helper()
	req := newRequest(method, path, body)
	req.Header.Set("X-Task-ID", f.taskID)
	req.Header.Set("X-Agent-ID", f.agentID)
	req.Header.Set("X-Actor-Source", "task_token")
	// "id" is the workspace in the router; "planId" is the plan. No "taskId":
	// those routes do not declare that param.
	return withURLParams(req, "id", testWorkspaceID)
}

// Production registers the plan write and submit routes without a taskId URL
// param. Before this guard the handler demanded one anyway and answered every
// agent write and submit with 400 "invalid task_id", so no agent could ever
// submit a plan; the older tests injected taskId by hand and hid it.
func TestPlanWriteAndSubmitWorkWithoutTaskIDPathParam(t *testing.T) {
	f := newAskPlanFixture(t)
	var created planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": "Release plan", "outline": []string{"Goal"},
		}),
	).Want(http.StatusCreated).JSON(&created)

	writeReq := taskTokenRequestWithoutPathTask(t, f, http.MethodPut,
		"/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections",
		map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Ship it"},
		})
	writeReq = withURLParams(writeReq, "planId", created.ID)
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection, writeReq).Want(http.StatusOK).JSON(&written)
	if written.Revision != created.Revision+1 {
		t.Fatalf("revision = %d, want %d", written.Revision, created.Revision+1)
	}

	submitReq := taskTokenRequestWithoutPathTask(t, f, http.MethodPost,
		"/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit",
		map[string]any{"revision": written.Revision})
	submitReq = withURLParams(submitReq, "planId", created.ID)
	testutil.Call(t, testHandler.SubmitPlan, submitReq).Want(http.StatusAccepted)

	// Submitting parks the run, which is what makes the verdict resume it.
	if status := dbfx.Count(t, `SELECT count(*) FROM agent_task_queue WHERE id=$1 AND status='blocked'`, f.taskID); status != 1 {
		t.Fatalf("task not parked as blocked after submit")
	}
}

// A path task that disagrees with the token is still a refusal, param or not.
func TestAskRouteRefusesMismatchedPathTask(t *testing.T) {
	f := newAskPlanFixture(t)
	req := taskTokenRequestWithoutPathTask(t, f, http.MethodPost,
		"/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody())
	req = withURLParams(req, "taskId", "99999999-9999-4999-8999-999999999999")
	testutil.Call(t, testHandler.SubmitAsk, req).Want(http.StatusForbidden)
}

func TestPlanCreateGateRefusesNonPlanningIssue(t *testing.T) {
	f := newAskPlanFixture(t)
	dbfx.Exec(t, `UPDATE issue SET status='in_progress' WHERE id=$1`, f.issueID)
	req := agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
		"title": "Release plan", "outline": []string{"Goal", "Steps"},
	})
	testutil.Call(t, testHandler.CreatePlan, req).Want(http.StatusConflict)
}

func TestPlanCreateGateRefusesSecondOpenPlan(t *testing.T) {
	f := newAskPlanFixture(t)
	first := agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
		"title": "First plan", "outline": []string{"Goal"},
	})
	testutil.Call(t, testHandler.CreatePlan, first).Want(http.StatusCreated)
	second := agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
		"title": "Second plan", "outline": []string{"Goal"},
	})
	testutil.Call(t, testHandler.CreatePlan, second).Want(http.StatusConflict)
}

func createPlanForTask(t *testing.T, f askPlanFixture, title string, outline []string) planResponse {
	t.Helper()
	var plan planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": title, "outline": outline,
		}),
	).Want(http.StatusCreated).JSON(&plan)
	return plan
}

func reassignAskPlanTask(t *testing.T, f askPlanFixture) askPlanFixture {
	t.Helper()
	next := f
	next.agentID = dbfx.Agent(t, "Replacement Plan Agent", f.runtimeID)
	dbfx.Exec(t, `UPDATE issue SET assignee_type='agent', assignee_id=$2 WHERE id=$1`, f.issueID, next.agentID)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, f.taskID)
	next.taskID = dbfx.Task(t, next.agentID, testutil.Cols{
		"issue_id": f.issueID, "runtime_id": f.runtimeID, "status": "running",
	})
	return next
}

func TestReassignedIssueAssigneeCanSubmitOpenPlanFromEarlierTask(t *testing.T) {
	f := newAskPlanFixture(t)
	created := createPlanForTask(t, f, "First task plan", []string{"Goal"})

	next := reassignAskPlanTask(t, f)
	write := agentPlanRequest(t, next, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
		"base_revision": created.Revision,
		"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Updated by current assignee"},
	})
	var updated planResponse
	testutil.Call(t, testHandler.WritePlanSection, write).Want(http.StatusOK).JSON(&updated)
	var submitted planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, next, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": updated.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&submitted)
	if submitted.Status != "in_review" || submitted.TaskID != next.taskID {
		t.Fatalf("submitted plan = %#v, want in_review on task %s", submitted, next.taskID)
	}
}

func TestCurrentAssigneeCanReplaceOpenPlanFromEarlierTask(t *testing.T) {
	f := newAskPlanFixture(t)
	previous := createPlanForTask(t, f, "First task plan", []string{"Goal"})

	next := reassignAskPlanTask(t, f)
	replacement := createPlanForTask(t, next, "Replacement plan", []string{"Goal", "Steps"})
	if replacement.ID == previous.ID {
		t.Fatalf("replacement reused previous plan id %s", previous.ID)
	}
	var previousStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, previous.ID).Scan(&previousStatus)
	if previousStatus != "cancelled" {
		t.Fatalf("previous plan status = %q, want cancelled", previousStatus)
	}
}

func TestPlanWriteSectionRevisionFence(t *testing.T) {
	f := newAskPlanFixture(t)
	var created planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": "Release plan", "outline": []string{"Goal"},
		}),
	).Want(http.StatusCreated).JSON(&created)

	// A stale base_revision must be refused with the current revision.
	stale := agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
		"base_revision": created.Revision + 99,
		"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Ship it"},
	})
	testutil.Call(t, testHandler.WritePlanSection, stale).Want(http.StatusConflict)

	// The correct base_revision writes and bumps the revision.
	ok := agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
		"base_revision": created.Revision,
		"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Ship it"},
	})
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection, ok).Want(http.StatusOK).JSON(&written)
	if written.Revision != created.Revision+1 {
		t.Fatalf("revision = %d, want %d", written.Revision, created.Revision+1)
	}
}

func TestPlanRoutesRejectAnotherTask(t *testing.T) {
	owner := newAskPlanFixture(t)
	other := owner
	other.agentID = dbfx.Agent(t, "Other Plan Agent", owner.runtimeID)
	other.issueID = dbfx.Issue(t, "other plan issue", testutil.Cols{"status": "planing_2", "assignee_type": "agent", "assignee_id": other.agentID})
	other.taskID = dbfx.Task(t, other.agentID, testutil.Cols{"issue_id": other.issueID, "runtime_id": owner.runtimeID, "status": "running"})
	var plan planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, owner, http.MethodPost, "/plans", map[string]any{
			"title": "Owner plan", "outline": []string{"Goal"},
		}),
	).Want(http.StatusCreated).JSON(&plan)
	write := agentPlanRequest(t, other, http.MethodPut, "/sections", plan.ID, map[string]any{
		"base_revision": plan.Revision,
		"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Other agent"},
	})
	testutil.Call(t, testHandler.WritePlanSection, write).Want(http.StatusForbidden)
	submit := agentPlanRequest(t, other, http.MethodPost, "/submit", plan.ID, map[string]any{"revision": plan.Revision})
	testutil.Call(t, testHandler.SubmitPlan, submit).Want(http.StatusForbidden)
}

func TestPlanVerdictApproveWritesDescriptionAndResumes(t *testing.T) {
	f := newAskPlanFixture(t)
	// Create + write a section, then submit (which parks the task).
	var created planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": "Release plan", "outline": []string{"Goal"},
		}),
	).Want(http.StatusCreated).JSON(&created)
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Ship on Thursday"},
		}),
	).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='running' WHERE id=$1`, f.taskID) // submit needs a running task
	submitReq := agentPlanRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
		"revision": created.Revision + 1,
	})
	testutil.Call(t, testHandler.SubmitPlan, submitReq).Want(http.StatusAccepted)

	// Human approves the plan.
	verdictReq := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
		"revision": created.Revision + 1, "verdict": "approve",
	})
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(verdictReq, "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusOK)

	// The plan must be approved with provenance recorded.
	var planStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, created.ID).Scan(&planStatus)
	if planStatus != "approved" {
		t.Fatalf("plan status = %q, want approved", planStatus)
	}
	// The issue description must carry the rendered plan.
	var description string
	dbfx.QueryRow(t, `SELECT description FROM issue WHERE id=$1`, f.issueID).Scan(&description)
	if !strings.Contains(description, "Ship on Thursday") {
		t.Fatalf("issue description not promoted: %q", description)
	}
	// A review row must be recorded.
	if n := dbfx.Count(t, `SELECT count(*) FROM agent_plan_review WHERE plan_id=$1 AND verdict='approve'`, created.ID); n != 1 {
		t.Fatalf("no approve review recorded")
	}
	// A resume task must exist with the plan_verdict evidence kind.
	var resumeKind string
	dbfx.QueryRow(t, `SELECT trigger_evidence_kind FROM agent_task_queue WHERE issue_id=$1 AND status='queued' AND rerun_of_task_id IS NOT NULL`, f.issueID).Scan(&resumeKind)
	if resumeKind != "plan_verdict" {
		t.Fatalf("resume task evidence = %q, want plan_verdict", resumeKind)
	}
}

// submittedPlan parks the task behind an in_review plan and returns its id +
// the revision the human will fence on. Shared by the three verdict tests.
func submittedPlan(t *testing.T, f askPlanFixture) (string, int32) {
	t.Helper()
	var plan planResponse
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": "Release plan", "outline": []string{"Goal"},
		}),
	).Want(http.StatusCreated).JSON(&plan)
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+plan.ID+"/sections", plan.ID, map[string]any{
			"base_revision": plan.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Ship on Thursday"},
		}),
	).Want(http.StatusOK)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='running' WHERE id=$1`, f.taskID)
	submit := plan.Revision + 1
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+plan.ID+"/submit", plan.ID, map[string]any{"revision": submit}),
	).Want(http.StatusAccepted)
	return plan.ID, submit
}

func TestPlanVerdictChangesRequestedNeedsComment(t *testing.T) {
	f := newAskPlanFixture(t)
	planID, rev := submittedPlan(t, f)
	verdictReq := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+planID+"/verdict", map[string]any{
		"revision": rev, "verdict": "changes_requested",
	})
	// No comment and no note must be refused — the team-room rule.
	testutil.Call(t, testHandler.ReviewPlan, withURLParams(verdictReq, "id", testWorkspaceID, "planId", planID)).Want(http.StatusBadRequest)

	// With a comment it is accepted; the plan goes to changes_requested (not
	// approved — the description must NOT be promoted) and the run resumes.
	withComment := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+planID+"/verdict", map[string]any{
		"revision": rev, "verdict": "changes_requested", "comments": []string{"Tighten the rollback step"},
	})
	testutil.Call(t, testHandler.ReviewPlan, withURLParams(withComment, "id", testWorkspaceID, "planId", planID)).Want(http.StatusOK)
	var status string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, planID).Scan(&status)
	if status != "changes_requested" {
		t.Fatalf("plan status = %q, want changes_requested", status)
	}
	// changes_requested must NOT promote the plan into the description. The
	// issue description is untouched (NULL here) — coalesce so the scan works
	// whether or not the fixture seeded one.
	var description string
	dbfx.QueryRow(t, `SELECT COALESCE(description,'') FROM issue WHERE id=$1`, f.issueID).Scan(&description)
	if strings.Contains(description, "Ship on Thursday") {
		t.Fatalf("changes_requested promoted the description: %q", description)
	}
}

func TestPlanVerdictCancelFreesIssueForNewPlan(t *testing.T) {
	f := newAskPlanFixture(t)
	planID, rev := submittedPlan(t, f)
	verdictReq := newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+planID+"/verdict", map[string]any{
		"revision": rev, "verdict": "cancel",
	})
	testutil.Call(t, testHandler.ReviewPlan, withURLParams(verdictReq, "id", testWorkspaceID, "planId", planID)).Want(http.StatusOK)
	var status string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, planID).Scan(&status)
	if status != "cancelled" {
		t.Fatalf("plan status = %q, want cancelled", status)
	}
	// The verdict re-queues a resume run for the issue, so a second plan is
	// correctly refused: the gate sees the queued resume as another active
	// task. That is the non-blocking design — the human's cancel hands the
	// issue back to the agent to continue, it does not leave the issue idle.
	// The cancelled plan no longer holds the one-open-plan slot
	// (idx_ap_one_open excludes it); once the resume run is claimed the next
	// plan is accepted.
	testutil.Call(t, testHandler.CreatePlan,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/plans", map[string]any{
			"title": "Second plan", "outline": []string{"Goal"},
		},
		)).Want(http.StatusConflict)
}

func TestCancelParkedTaskWithdrawsCard(t *testing.T) {
	f := newAskPlanFixture(t)
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)

	// Cancelling the parked task must withdraw its open card (amendment 3).
	if _, err := testHandler.TaskService.CancelTask(t.Context(), parseUUID(f.taskID)); err != nil {
		t.Fatalf("cancel parked task: %v", err)
	}
	var cardStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_question_card WHERE id=$1`, ask.CardID).Scan(&cardStatus)
	if cardStatus != "withdrawn" {
		t.Fatalf("card status after cancel = %q, want withdrawn", cardStatus)
	}
}

func TestGetIssueAskPlanReturnsOpenState(t *testing.T) {
	f := newAskPlanFixture(t)
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)

	req := newRequest(http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/issues/"+f.issueID+"/ask-plan", nil)
	var state askPlanStateResponse
	testutil.Call(t, testHandler.GetIssueAskPlan,
		withURLParams(req, "id", testWorkspaceID, "issueId", f.issueID),
	).Want(http.StatusOK).JSON(&state)
	if len(state.QuestionCards) != 1 || state.QuestionCards[0].ID != ask.CardID {
		t.Fatalf("ask-plan state = %#v", state)
	}
}

func TestParkReportRecordsSession(t *testing.T) {
	f := newAskPlanFixture(t)
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted)

	// The daemon's park report records the session on the blocked row.
	parkReq := newDaemonTokenRequest(http.MethodPost, "/blocked", map[string]any{
		"session_id": "sess-parked-1", "work_dir": "/tmp/wd",
	}, testWorkspaceID, "park-daemon")
	testutil.Call(t, testHandler.BlockTask, withURLParam(parkReq, "taskId", f.taskID)).Want(http.StatusOK)

	var sessionID string
	dbfx.QueryRow(t, `SELECT COALESCE(session_id,'') FROM agent_task_queue WHERE id=$1`, f.taskID).Scan(&sessionID)
	if sessionID != "sess-parked-1" {
		t.Fatalf("parked session = %q, want sess-parked-1", sessionID)
	}
	// A park report against a non-blocked task is an advisory no-op.
	other := newDaemonTokenRequest(http.MethodPost, "/blocked", map[string]any{"session_id": "x"}, testWorkspaceID, "park-daemon")
	testutil.Call(t, testHandler.BlockTask, withURLParam(other, "taskId", f.taskID)).Want(http.StatusOK)
}

func TestEmptyParkReportPreservesPinnedSession(t *testing.T) {
	f := newAskPlanFixture(t)
	// A runtime may report its session while running, then return no session
	// when the daemon interrupts it after an ask parks the task.
	pin := newDaemonTokenRequest(http.MethodPost, "/session", map[string]any{
		"session_id": "sess-pinned", "work_dir": "/workspace/fixture",
	}, testWorkspaceID, "park-daemon")
	testutil.Call(t, testHandler.PinTaskSession, withURLParam(pin, "taskId", f.taskID)).Want(http.StatusNoContent)
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+f.taskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)
	park := newDaemonTokenRequest(http.MethodPost, "/blocked", map[string]any{}, testWorkspaceID, "park-daemon")
	testutil.Call(t, testHandler.BlockTask, withURLParam(park, "taskId", f.taskID)).Want(http.StatusOK)
	var sessionID string
	dbfx.QueryRow(t, `SELECT COALESCE(session_id,'') FROM agent_task_queue WHERE id=$1`, f.taskID).Scan(&sessionID)
	if sessionID != "sess-pinned" {
		t.Fatalf("parked session = %q, want the pinned session", sessionID)
	}
	answer := newRequest(http.MethodPost, "/answer", map[string]any{
		"answers": []map[string]any{{"selected": []int{0}}},
	})
	var response map[string]any
	testutil.Call(t, testHandler.AnswerQuestionCard,
		withURLParams(answer, "id", testWorkspaceID, "cardId", ask.CardID),
	).Want(http.StatusOK).JSON(&response)
	resumeID, _ := response["resume_task"].(string)
	if resumeID == "" {
		t.Fatalf("no resume task in answer response: %#v", response)
	}
	var sourceSession string
	dbfx.QueryRow(t, `SELECT COALESCE(parked.session_id,'') FROM agent_task_queue resumed JOIN agent_task_queue parked ON parked.id=resumed.rerun_of_task_id WHERE resumed.id=$1`, resumeID).Scan(&sourceSession)
	if sourceSession != "sess-pinned" {
		t.Fatalf("resume source session = %q, want sess-pinned", sourceSession)
	}
}

func TestPlanTakeoverSupersedesAndRetiresOrphanedBlockedTask(t *testing.T) {
	f := newAskPlanFixtureWithDaemon(t, "takeover-daemon-a", "Plan Agent A")
	created := createPlanForTask(t, f, "Agent A plan", []string{"Goal"})
	var submitted planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": created.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&submitted)

	// Agent A's task is now blocked awaiting verdict, with a plan_review inbox row.
	// Owner requests changes -> resume task A2 enqueued -> A2 fails.
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
			"revision": submitted.Revision,
			"verdict":  "changes_requested",
			"note":     "Needs more detail",
		}), "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusOK)

	var resumeA string
	dbfx.QueryRow(t, `SELECT id FROM agent_task_queue WHERE rerun_of_task_id=$1`, f.taskID).Scan(&resumeA)
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='running', dispatched_at=now(), started_at=now() WHERE id=$1`, resumeA)
	if _, err := testHandler.TaskService.FailTask(t.Context(), parseUUID(resumeA), "provider_quota_limit", "", "", "", "provider_quota_limit", false, "", ""); err != nil {
		t.Fatalf("fail Agent A resume task: %v", err)
	}

	// Reassign issue to Agent B and start task B1.
	runtimeB := dbfx.Runtime(t, "takeover-rt-b", testutil.Cols{"provider": "claude", "status": "online", "daemon_id": "takeover-daemon-b"})
	agentB := dbfx.Agent(t, "Plan Agent B", runtimeB)
	dbfx.Exec(t, `UPDATE issue SET assignee_type='agent', assignee_id=$1 WHERE id=$2`, agentB, f.issueID)
	taskB := dbfx.Task(t, agentB, testutil.Cols{"issue_id": f.issueID, "runtime_id": runtimeB, "status": "running"})
	fB := askPlanFixture{runtimeID: runtimeB, agentID: agentB, issueID: f.issueID, taskID: taskB}

	// Agent B supersedes with a new plan -> Agent A's plan is cancelled. Agent
	// A's parked task was already settled completed at the changes_requested
	// verdict (M-928: the resume was enqueued there), so the supersede's
	// orphan retire is a no-op here — it stays for parks whose resume never
	// enqueued.
	planB := createPlanForTask(t, fB, "Agent B plan", []string{"Goal"})
	if planB.ID == created.ID {
		t.Fatalf("expected new plan id, got %s", planB.ID)
	}
	var planAStatus, taskAStatus string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, created.ID).Scan(&planAStatus)
	dbfx.QueryRow(t, `SELECT status FROM agent_task_queue WHERE id=$1`, f.taskID).Scan(&taskAStatus)
	if planAStatus != "cancelled" {
		t.Fatalf("old plan status = %q, want cancelled", planAStatus)
	}
	if taskAStatus != "completed" {
		t.Fatalf("settled parked task status = %q, want completed", taskAStatus)
	}

	// Agent B writes, submits, and Owner approves cleanly.
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, fB, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+planB.ID+"/sections", planB.ID, map[string]any{
			"base_revision": planB.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Agent B final plan"},
		}),
	).Want(http.StatusOK).JSON(&written)
	var subB planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, fB, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+planB.ID+"/submit", planB.ID, map[string]any{
			"revision": written.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&subB)

	var verdictResp map[string]any
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+planB.ID+"/verdict", map[string]any{
			"revision": subB.Revision,
			"verdict":  "approve",
		}), "id", testWorkspaceID, "planId", planB.ID),
	).Want(http.StatusOK).JSON(&verdictResp)
	resumeB, _ := verdictResp["resume_task"].(string)
	if resumeB == "" {
		t.Fatalf("expected resume_task for Agent B, got %#v", verdictResp)
	}
	var resumeBAgent string
	dbfx.QueryRow(t, `SELECT agent_id FROM agent_task_queue WHERE id=$1`, resumeB).Scan(&resumeBAgent)
	if resumeBAgent != agentB {
		t.Fatalf("resume task agent_id = %s, want %s", resumeBAgent, agentB)
	}
}

func TestPlanDraftAcrossFailedTaskAndTakeoverSubmit(t *testing.T) {
	f := newAskPlanFixture(t)
	created := createPlanForTask(t, f, "Draft plan", []string{"Goal"})

	// Task T1 fails before submitting.
	if _, err := testHandler.TaskService.FailTask(t.Context(), parseUUID(f.taskID), "http_400", "", "", "", "error", false, "", ""); err != nil {
		t.Fatalf("fail T1: %v", err)
	}

	// Reassign to Agent B in task T2; T2 writes and submits the existing draft.
	runtimeB := dbfx.Runtime(t, "draft-rt-b", testutil.Cols{"provider": "claude", "status": "online", "daemon_id": "draft-daemon-b"})
	agentB := dbfx.Agent(t, "Draft Agent B", runtimeB)
	dbfx.Exec(t, `UPDATE issue SET assignee_type='agent', assignee_id=$1 WHERE id=$2`, agentB, f.issueID)
	taskB := dbfx.Task(t, agentB, testutil.Cols{"issue_id": f.issueID, "runtime_id": runtimeB, "status": "running"})
	fB := askPlanFixture{runtimeID: runtimeB, agentID: agentB, issueID: f.issueID, taskID: taskB}

	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, fB, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Completed by T2"},
		}),
	).Want(http.StatusOK).JSON(&written)
	var sub planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, fB, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": written.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&sub)

	// agent_id on agent_plan must now reflect Agent B.
	var planAgentID string
	dbfx.QueryRow(t, `SELECT agent_id FROM agent_plan WHERE id=$1`, created.ID).Scan(&planAgentID)
	if planAgentID != agentB {
		t.Fatalf("agent_plan.agent_id = %s, want %s", planAgentID, agentB)
	}

	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
			"revision": sub.Revision,
			"verdict":  "approve",
		}), "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusOK)
}

func TestPlanVerdictApproveWithPendingTaskRaceCommitsVerdict(t *testing.T) {
	f := newAskPlanFixture(t)
	created := createPlanForTask(t, f, "Race plan", []string{"Goal"})
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Promoted body"},
		}),
	).Want(http.StatusOK).JSON(&written)
	var sub planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": written.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&sub)

	// Another queued task already holds the pending slot for (issue, agent).
	queuedID := dbfx.Task(t, f.agentID, testutil.Cols{
		"issue_id":   f.issueID,
		"runtime_id": f.runtimeID,
		"status":     "queued",
	})

	var okResp map[string]any
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
			"revision": sub.Revision,
			"verdict":  "approve",
		}), "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusOK).JSON(&okResp)
	if okResp["resume_task"] != queuedID {
		t.Fatalf("verdict resume_task = %v, want attached queued task %s", okResp["resume_task"], queuedID)
	}

	var planStatus, desc, evidenceKind, handoff string
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, created.ID).Scan(&planStatus)
	dbfx.QueryRow(t, `SELECT description FROM issue WHERE id=$1`, f.issueID).Scan(&desc)
	dbfx.QueryRow(t, `SELECT COALESCE(trigger_evidence_kind,''), COALESCE(handoff_note,'') FROM agent_task_queue WHERE id=$1`, queuedID).Scan(&evidenceKind, &handoff)
	if planStatus != "approved" {
		t.Fatalf("plan status = %q, want approved", planStatus)
	}
	if !strings.Contains(desc, "Promoted body") {
		t.Fatalf("issue description = %q, want Promoted body", desc)
	}
	if evidenceKind != "plan_verdict" || !strings.Contains(handoff, "APPROVED") {
		t.Fatalf("queued task not attached: evidence=%q handoff=%q", evidenceKind, handoff)
	}
}

func TestRoleAgentPlanApproveAndAskAnswerResumeAndClaim(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	withFeatureFlag(t, testHandler, featureflags.AgentRoleType, true)

	runtimeID := dbfx.Runtime(t, "role-rt", testutil.Cols{"provider": "claude", "status": "online", "daemon_id": "role-daemon"})
	roleAgentID := dbfx.Agent(t, "Role Architect Test", runtimeID)
	dbfx.Exec(t, `UPDATE agent SET subtype='role', runtime_id=NULL WHERE id=$1`, roleAgentID)

	tierID := dbfx.Insert(t, "model_tier", testutil.Cols{
		"workspace_id":   testWorkspaceID,
		"name":           "role-test-tier",
		"idx":            0,
		"provider":       "claude",
		"model":          "claude-opus",
		"provider_slots": 2,
		"enabled":        true,
		"manual_only":    false,
		"auto_pick":      true,
	})
	memberID := dbfx.Insert(t, "model_tier_member", testutil.Cols{
		"tier_id":        tierID,
		"position":       0,
		"provider":       "claude",
		"model":          "claude-opus",
		"runtime_id":     runtimeID,
		"provider_slots": 2,
		"enabled":        true,
	})

	issueID := dbfx.Issue(t, "role askplan issue", testutil.Cols{"status": "planing_2", "assignee_type": "agent", "assignee_id": roleAgentID})
	dbfx.Cleanup(t, `DELETE FROM agent_question_card WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan_comment WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan_section_version WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan WHERE issue_id = $1`, issueID)
	dbfx.Cleanup(t, `DELETE FROM agent_plan_review WHERE plan_id IN (SELECT id FROM agent_plan WHERE issue_id = $1)`, issueID)
	dbfx.Cleanup(t, `DELETE FROM inbox_item WHERE issue_id = $1`, issueID)

	// Subcase A: Role agent submits plan -> Owner approves -> resume task stamped & claimable.
	planTaskID := dbfx.Task(t, roleAgentID, testutil.Cols{
		"issue_id":       issueID,
		"runtime_id":     runtimeID,
		"tier_id":        tierID,
		"tier_member_id": memberID,
		"status":         "running",
	})
	fPlan := askPlanFixture{runtimeID: runtimeID, agentID: roleAgentID, issueID: issueID, taskID: planTaskID}
	created := createPlanForTask(t, fPlan, "Role plan", []string{"Goal"})
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, fPlan, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Role plan body"},
		}),
	).Want(http.StatusOK).JSON(&written)
	var sub planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, fPlan, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": written.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&sub)

	var approveResp map[string]any
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
			"revision": sub.Revision,
			"verdict":  "approve",
		}), "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusOK).JSON(&approveResp)
	planResumeID, _ := approveResp["resume_task"].(string)
	if planResumeID == "" {
		t.Fatalf("missing resume_task in Role plan approve: %#v", approveResp)
	}
	var gotRT, gotTier, gotMember string
	dbfx.QueryRow(t, `SELECT runtime_id, tier_id, tier_member_id FROM agent_task_queue WHERE id=$1`, planResumeID).Scan(&gotRT, &gotTier, &gotMember)
	if gotRT != runtimeID || gotTier != tierID || gotMember != memberID {
		t.Fatalf("plan resume stamps = (%s,%s,%s), want (%s,%s,%s)", gotRT, gotTier, gotMember, runtimeID, tierID, memberID)
	}
	claimed, err := testHandler.Queries.ClaimAgentTask(t.Context(), db.ClaimAgentTaskParams{
		AgentID:          parseUUID(roleAgentID),
		RuntimeID:        parseUUID(runtimeID),
		PrepareLeaseSecs: 60,
	})
	if err != nil || uuidToString(claimed.ID) != planResumeID {
		t.Fatalf("ClaimAgentTask(plan resume) = (%v, %v), want %s", claimed.ID, err, planResumeID)
	}
	// Finish claimed task so Subcase B has no active task on the issue.
	dbfx.Exec(t, `UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1`, planResumeID)

	// Subcase B: Role agent submits ask -> Owner answers -> resume task stamped & claimable.
	askTaskID := dbfx.Task(t, roleAgentID, testutil.Cols{
		"issue_id":       issueID,
		"runtime_id":     runtimeID,
		"tier_id":        tierID,
		"tier_member_id": memberID,
		"status":         "running",
	})
	fAsk := askPlanFixture{runtimeID: runtimeID, agentID: roleAgentID, issueID: issueID, taskID: askTaskID}
	var ask askResponse
	testutil.Call(t, testHandler.SubmitAsk,
		agentAskRequest(t, fAsk, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/tasks/"+askTaskID+"/ask", validAskBody()),
	).Want(http.StatusAccepted).JSON(&ask)
	var answerResp map[string]any
	testutil.Call(t, testHandler.AnswerQuestionCard,
		withURLParams(newRequest(http.MethodPost, "/answer", map[string]any{
			"answers": []map[string]any{{"selected": []int{0}}},
		}), "id", testWorkspaceID, "cardId", ask.CardID),
	).Want(http.StatusOK).JSON(&answerResp)
	askResumeID, _ := answerResp["resume_task"].(string)
	if askResumeID == "" {
		t.Fatalf("missing resume_task in Role ask answer: %#v", answerResp)
	}
	claimedAsk, err := testHandler.Queries.ClaimAgentTask(t.Context(), db.ClaimAgentTaskParams{
		AgentID:          parseUUID(roleAgentID),
		RuntimeID:        parseUUID(runtimeID),
		PrepareLeaseSecs: 60,
	})
	if err != nil || uuidToString(claimedAsk.ID) != askResumeID {
		t.Fatalf("ClaimAgentTask(ask resume) = (%v, %v), want %s", claimedAsk.ID, err, askResumeID)
	}
}

func TestPlanVerdictPostCommitResumeFailureArchivedAgent(t *testing.T) {
	f := newAskPlanFixture(t)
	created := createPlanForTask(t, f, "Archive test plan", []string{"Goal"})
	var written planResponse
	testutil.Call(t, testHandler.WritePlanSection,
		agentPlanRequest(t, f, http.MethodPut, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/sections", created.ID, map[string]any{
			"base_revision": created.Revision,
			"section":       map[string]any{"section_id": "s1", "heading": "Goal", "markdown": "Archived agent promoted body"},
		}),
	).Want(http.StatusOK).JSON(&written)
	var sub planResponse
	testutil.Call(t, testHandler.SubmitPlan,
		agentPlanRequest(t, f, http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/submit", created.ID, map[string]any{
			"revision": written.Revision,
		}),
	).Want(http.StatusAccepted).JSON(&sub)

	// Archive the agent before Owner clicks Approve.
	dbfx.Exec(t, `UPDATE agent SET archived_at = now() WHERE id = $1`, f.agentID)

	var errResp map[string]any
	testutil.Call(t, testHandler.ReviewPlan,
		withURLParams(newRequest(http.MethodPost, "/api/workspaces/"+testWorkspaceID+"/plans/"+created.ID+"/verdict", map[string]any{
			"revision": sub.Revision,
			"verdict":  "approve",
		}), "id", testWorkspaceID, "planId", created.ID),
	).Want(http.StatusConflict).JSON(&errResp)
	if errResp["code"] != "parked_agent_archived" {
		t.Fatalf("verdict error = %#v, want code=parked_agent_archived", errResp)
	}

	var planStatus, desc string
	var unarchivedInbox int
	dbfx.QueryRow(t, `SELECT status FROM agent_plan WHERE id=$1`, created.ID).Scan(&planStatus)
	dbfx.QueryRow(t, `SELECT description FROM issue WHERE id=$1`, f.issueID).Scan(&desc)
	dbfx.QueryRow(t, `SELECT count(*) FROM inbox_item WHERE issue_id=$1 AND type='plan_review' AND archived=false`, f.issueID).Scan(&unarchivedInbox)
	if planStatus != "approved" {
		t.Fatalf("plan status = %q, want approved", planStatus)
	}
	if !strings.Contains(desc, "Archived agent promoted body") {
		t.Fatalf("issue description = %q, want promoted body", desc)
	}
	if unarchivedInbox != 0 {
		t.Fatalf("unarchived plan_review inbox rows = %d, want 0", unarchivedInbox)
	}
}

// keep the generated and encoding imports used even if a future edit drops a
// direct reference.
var _ = db.AgentQuestionCard{}
var _ = json.Marshal
var _ = strings.Contains
