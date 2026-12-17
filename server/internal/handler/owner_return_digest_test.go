package handler

// M-833: the owner return digest endpoint and the human-only confirm/reopen
// actions on auto-default cards.
//
// The contract pinned here:
//
//  1. GET /api/workspaces/{id}/owner-return-digest returns the pending wait
//     cards, the open plans and the recent auto_default cards, is owner-only,
//     and returns empty lists (not an error) for a workspace with none.
//  2. Confirm/reopen are compare-and-set on the card: they refuse with 409
//     (not 500) a card that is not an auto_default answer, and refuse before
//     writing any comment or decision record. A confirmed card writes exactly
//     one decision record with the human as actor; a reopened card is open
//     again with no person named.
//  3. The interactions surface carries the offline floor, and a bad offline
//     value does not half-apply the online value.

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// ownerDigestFixture is the shared test workspace (dbfx, owned by testUserID)
// with one auto_default card, one wait card and one in-review plan. Rows are
// cleaned up per test by dbfx.
type ownerDigestFixture struct {
	waitCardID string
	autoCardID string
	planID     string
}

// newOwnerDigestFixture builds one card per category in the shared workspace.
func newOwnerDigestFixture(t *testing.T) ownerDigestFixture {
	t.Helper()
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := ownerDigestFixture{}
	projectID := dbfx.Project(t, "M-833 digest project")
	issueID := dbfx.Issue(t, "M-833 digest issue", testutil.Cols{"project_id": projectID, "status": "todo"})
	agentID := dbfx.Agent(t, "M-833 digest agent", handlerTestRuntimeID(t))
	taskID := dbfx.Task(t, agentID, testutil.Cols{"issue_id": issueID, "status": "blocked",
		"runtime_id": handlerTestRuntimeID(t)})

	f.waitCardID = dbfx.Insert(t, "agent_question_card", testutil.Cols{
		"workspace_id": testWorkspaceID, "issue_id": issueID, "task_id": taskID,
		"agent_id": agentID, "status": "open", "questions": "[]", "timeout_action": "wait",
	})
	f.autoCardID = dbfx.Insert(t, "agent_question_card", testutil.Cols{
		"workspace_id": testWorkspaceID, "issue_id": issueID, "task_id": taskID,
		"agent_id": agentID, "status": "answered",
		"questions": `[{"prompt":"Which release day?","options":[{"label":"Thursday"},{"label":"Friday"}]}]`,
		"answers":   `[{"selected":[0]}]`, "answered_at": "now()",
		"timeout_action": "auto_approve", "answered_by_type": "auto_default",
	})
	f.planID = dbfx.Insert(t, "agent_plan", testutil.Cols{
		"workspace_id": testWorkspaceID, "issue_id": issueID, "task_id": taskID,
		"agent_id": agentID, "title": "M-833 open plan", "status": "in_review",
		"revision": 1, "submitted_revision": 1, "sections": "[]",
	})
	return f
}

// digestBody is the GET response shape.
type digestBody struct {
	WaitCards   []cardResponse `json:"wait_cards"`
	OpenPlans   []planResponse `json:"open_plans"`
	AutoDefault []cardResponse `json:"auto_default_cards"`
}

func (f ownerDigestFixture) digestRequest(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	req := newRequest(method, path, body)
	req.Header.Set("X-Workspace-ID", testWorkspaceID)
	req.Header.Set("X-Actor-Source", "member")
	return withURLParams(req, "id", testWorkspaceID, "workspaceId", testWorkspaceID, "cardId", f.autoCardID)
}

func readDigest(t *testing.T, h *Handler, f ownerDigestFixture) digestBody {
	t.Helper()
	w := testutil.Call(t, h.GetOwnerReturnDigest, f.digestRequest(t, http.MethodGet,
		"/api/workspaces/"+testWorkspaceID+"/owner-return-digest", nil)).Want(http.StatusOK)
	var body digestBody
	w.JSON(&body)
	return body
}

// TestOwnerReturnDigest_ReturnsAllThreeCategories pins the GET contract: the
// response carries the wait card, the open plan and the auto_default card —
// the three things the digest item points at.
//
// The digest lists are workspace-scoped, and parallel ask tests park open
// wait cards in the same shared workspace (card.timeout_action defaults to
// 'wait'), so the wait-card assertion is containment by ID, never a global
// count (see the Testing rule in AGENTS.md).
func TestOwnerReturnDigest_ReturnsAllThreeCategories(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)

	body := readDigest(t, testHandler, f)
	if !slices.ContainsFunc(body.WaitCards, func(c cardResponse) bool { return c.ID == f.waitCardID }) {
		t.Fatalf("wait_cards = %+v, want to contain %s", body.WaitCards, f.waitCardID)
	}
	if len(body.OpenPlans) != 1 || body.OpenPlans[0].ID != f.planID {
		t.Fatalf("open_plans = %+v, want exactly %s", body.OpenPlans, f.planID)
	}
	if len(body.AutoDefault) != 1 || body.AutoDefault[0].ID != f.autoCardID {
		t.Fatalf("auto_default_cards = %+v, want exactly %s", body.AutoDefault, f.autoCardID)
	}
	// Questions must be real JSON arrays, not base64-encoded []byte from the
	// raw db row — the digest UI parses them into the ask-plan card shape.
	var questions []cardQuestion
	if err := json.Unmarshal(body.AutoDefault[0].Questions, &questions); err != nil {
		t.Fatalf("digest questions are not a JSON array: %v (%s)", err, body.AutoDefault[0].Questions)
	}
	if len(questions) != 1 || questions[0].Prompt != "Which release day?" {
		t.Fatalf("digest questions = %+v, want the seeded prompt", questions)
	}
}

// TestOwnerReturnDigest_RefusesNonOwner pins the owner-only gate: a member gets
// 403 instead of the workspace's pending decisions.
func TestOwnerReturnDigest_RefusesNonOwner(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)
	// demote the fixture user to a plain member
	dbfx.Exec(t, `UPDATE member SET role = 'member' WHERE workspace_id = $1 AND user_id = $2`,
		testWorkspaceID, testUserID)
	t.Cleanup(func() {
		dbfx.Exec(t, `UPDATE member SET role = 'owner' WHERE workspace_id = $1 AND user_id = $2`,
			testWorkspaceID, testUserID)
	})

	testutil.Call(t, testHandler.GetOwnerReturnDigest,
		f.digestRequest(t, http.MethodGet, "/api/workspaces/"+testWorkspaceID+"/owner-return-digest", nil)).
		Want(http.StatusForbidden)
}

// TestOwnerReturnDigest_EmptyWorkspaceIsNotAnError pins the skip rule at the API
// boundary: no pending work is an empty list, not a 500.
func TestOwnerReturnDigest_EmptyWorkspaceIsNotAnError(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	wsID := dbfx.Insert(t, "workspace", testutil.Cols{
		"name":     "M-833 digest empty",
		"slug":     "m833-digest-empty-" + strconv.Itoa(int(testUserID[0])),
		"settings": `{}`,
	})
	dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	t.Cleanup(func() { testPool.Exec(t.Context(), `DELETE FROM workspace WHERE id = $1`, wsID) })

	req := newRequest(http.MethodGet, "/api/workspaces/"+wsID+"/owner-return-digest", nil)
	req.Header.Set("X-Workspace-ID", wsID)
	req.Header.Set("X-Actor-Source", "member")
	req = withURLParams(req, "id", wsID, "workspaceId", wsID)

	w := testutil.Call(t, testHandler.GetOwnerReturnDigest, req).Want(http.StatusOK)
	// A nil slice would encode as null, which the client must not treat as a
	// list; the handler must return empty arrays for an empty workspace.
	var empty struct {
		WaitCards   []json.RawMessage `json:"wait_cards"`
		OpenPlans   []json.RawMessage `json:"open_plans"`
		AutoDefault []json.RawMessage `json:"auto_default_cards"`
	}
	w.JSON(&empty)
	if len(empty.WaitCards) != 0 || len(empty.OpenPlans) != 0 || len(empty.AutoDefault) != 0 {
		t.Fatalf("empty digest body = %s, want three empty arrays", w.Body.String())
	}
	var body digestBody
	w.JSON(&body)
	// Decode the raw body so nil vs empty is observable: the sweeper and this
	// read must both treat "no rows" as empty, never as an error.
	var raw struct {
		WaitCards   []json.RawMessage `json:"wait_cards"`
		OpenPlans   []json.RawMessage `json:"open_plans"`
		AutoDefault []json.RawMessage `json:"auto_default_cards"`
	}
	w.JSON(&raw)
	if raw.WaitCards == nil || raw.OpenPlans == nil || raw.AutoDefault == nil {
		t.Fatalf("expected empty (not null) digest arrays, got %s", w.Body.String())
	}
	if len(body.WaitCards) != 0 || len(body.OpenPlans) != 0 || len(body.AutoDefault) != 0 {
		t.Fatalf("expected empty digest, got %+v (body %s)", body, w.Body.String())
	}
}

// decisionRecordCountForCard counts decision records anchored on the card's
// confirmation comment.
func decisionRecordCountForCard(t *testing.T, cardID string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(t.Context(), `
		SELECT count(*) FROM issue_decision_record d
		JOIN agent_question_card c ON c.issue_id = d.issue_id
		WHERE c.id = $1`, cardID).Scan(&n); err != nil {
		t.Fatalf("count decision records: %v", err)
	}
	return n
}

// systemCommentCountForCard counts system comments on the card's issue (the
// confirm/reopen path posts exactly one).
func systemCommentCountForCard(t *testing.T, cardID string) int {
	t.Helper()
	var n int
	if err := testPool.QueryRow(t.Context(), `
		SELECT count(*) FROM comment c
		JOIN agent_question_card q ON q.id = $1 AND c.issue_id = q.issue_id
		WHERE c.author_type = 'system' AND c.type = 'system'`, cardID).Scan(&n); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	return n
}

// TestConfirmAutoDefaultQuestionCard_WritesOneDecisionRecord pins the human-only
// invariant: confirming an auto_default card records the decision once, with the
// human's id as actor and a system comment, and moves the card to a member
// answer.
func TestConfirmAutoDefaultQuestionCard_WritesOneDecisionRecord(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)

	before := decisionRecordCountForCard(t, f.autoCardID)
	if before != 0 {
		t.Fatalf("fixture already has %d decision records, want 0", before)
	}

	testutil.Call(t, testHandler.ConfirmAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost,
			"/api/question-cards/"+f.autoCardID+"/confirm-auto-default", nil)).
		Want(http.StatusOK)

	if after := decisionRecordCountForCard(t, f.autoCardID); after != before+1 {
		t.Fatalf("decision records = %d after confirm, want %d (exactly one)", after, before+1)
	}
	var byType, answeredBy string
	if err := testPool.QueryRow(t.Context(),
		`SELECT answered_by_type, COALESCE(answered_by::text, '') FROM agent_question_card WHERE id = $1`,
		f.autoCardID).Scan(&byType, &answeredBy); err != nil {
		t.Fatalf("read card: %v", err)
	}
	if byType != "member" || answeredBy != testUserID {
		t.Fatalf("card by-type %q answered_by %q, want member/%s (a human confirmed it)",
			byType, answeredBy, testUserID)
	}
	if n := systemCommentCountForCard(t, f.autoCardID); n != 1 {
		t.Fatalf("confirmation comments = %d, want 1", n)
	}
	// The decision record must carry the question and the chosen answer, not
	// just a card UUID a reader cannot interpret.
	var problem, decided string
	if err := testPool.QueryRow(t.Context(), `
		SELECT problem, decided FROM issue_decision_record
		WHERE issue_id = (SELECT issue_id FROM agent_question_card WHERE id = $1)`, f.autoCardID).
		Scan(&problem, &decided); err != nil {
		t.Fatalf("read decision record: %v", err)
	}
	if !strings.Contains(problem, "Which release day?") || !strings.Contains(decided, "Thursday") {
		t.Fatalf("decision record = %q / %q, want the question and chosen answer", problem, decided)
	}
}

// TestConfirmAutoDefaultQuestionCard_RefusesAlreadyConfirmed pins the CAS: a
// second confirm must not write a second decision record or a second comment,
// and must answer 409 rather than 500 (the review finding).
func TestConfirmAutoDefaultQuestionCard_RefusesAlreadyConfirmed(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)

	testutil.Call(t, testHandler.ConfirmAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost,
			"/api/question-cards/"+f.autoCardID+"/confirm-auto-default", nil)).
		Want(http.StatusOK)

	testutil.Call(t, testHandler.ConfirmAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost,
			"/api/question-cards/"+f.autoCardID+"/confirm-auto-default", nil)).
		Want(http.StatusConflict)

	if after := decisionRecordCountForCard(t, f.autoCardID); after != 1 {
		t.Fatalf("decision records = %d after a refused second confirm, want 1", after)
	}
	if n := systemCommentCountForCard(t, f.autoCardID); n != 1 {
		t.Fatalf("confirmation comments = %d after a refused second confirm, want 1", n)
	}
}

// TestConfirmAutoDefaultQuestionCard_RefusesHumanAnswer pins the CAS from the
// other side: a card the Owner answered themselves (answered_by_type='member')
// is not an auto_default answer and must not be confirmable, so the
// auto-default path cannot re-label a real decision.
func TestConfirmAutoDefaultQuestionCard_RefusesHumanAnswer(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)
	// Re-label the card as a real human answer.
	dbfx.Exec(t, `UPDATE agent_question_card SET answered_by_type = 'member', answered_by = $2
		WHERE id = $1`, f.autoCardID, testUserID)

	testutil.Call(t, testHandler.ConfirmAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost,
			"/api/question-cards/"+f.autoCardID+"/confirm-auto-default", nil)).
		Want(http.StatusConflict)
	if after := decisionRecordCountForCard(t, f.autoCardID); after != 0 {
		t.Fatalf("decision records = %d after a refused confirm, want 0", after)
	}
}

// TestReopenAutoDefaultQuestionCard_ReturnsItToOpen pins the revert path: the
// card goes back to open, the auto_default provenance is dropped, and a second
// reopen is a 409 not a 500.
func TestReopenAutoDefaultQuestionCard_ReturnsItToOpen(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)

	testutil.Call(t, testHandler.ReopenAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost, "/api/question-cards/"+f.autoCardID+"/reopen", nil)).
		Want(http.StatusOK)

	var status, byType, timeoutAction string
	if err := testPool.QueryRow(t.Context(),
		`SELECT status, answered_by_type, timeout_action FROM agent_question_card WHERE id = $1`, f.autoCardID).
		Scan(&status, &byType, &timeoutAction); err != nil {
		t.Fatalf("read card: %v", err)
	}
	if status != "open" || byType != "member" || timeoutAction != "wait" {
		t.Fatalf("card = %q/%q/%q, want open/member/wait (no person decided, Owner can answer)", status, byType, timeoutAction)
	}
	// A reopen alone must not invent a decision record; it leaves any existing
	// one for audit.
	if after := decisionRecordCountForCard(t, f.autoCardID); after != 0 {
		t.Fatalf("decision records = %d after a bare reopen, want 0", after)
	}

	testutil.Call(t, testHandler.ReopenAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost, "/api/question-cards/"+f.autoCardID+"/reopen", nil)).
		Want(http.StatusConflict)
}

// TestReopenedAutoDefaultCardIsListedAndAnswerable pins the other half of the
// revert path: a reopened card must be visible in the digest (as a wait card)
// and answerable through the normal human answer route, not stranded open.
func TestReopenedAutoDefaultCardIsListedAndAnswerable(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	f := newOwnerDigestFixture(t)

	testutil.Call(t, testHandler.ReopenAutoDefaultQuestionCard,
		f.digestRequest(t, http.MethodPost, "/api/question-cards/"+f.autoCardID+"/reopen", nil)).
		Want(http.StatusOK)

	if body := readDigest(t, testHandler, f); !slices.ContainsFunc(body.WaitCards, func(c cardResponse) bool {
		return c.ID == f.autoCardID
	}) {
		t.Fatalf("wait_cards = %+v, want the reopened card %s", body.WaitCards, f.autoCardID)
	}

	answerReq := f.digestRequest(t, http.MethodPost,
		"/api/workspaces/"+testWorkspaceID+"/question-cards/"+f.autoCardID+"/answer",
		map[string]any{"answers": []map[string]any{{"selected": []int{1}}}})
	testutil.Call(t, testHandler.AnswerQuestionCard, answerReq).Want(http.StatusOK)

	var status, byType string
	if err := testPool.QueryRow(t.Context(),
		`SELECT status, answered_by_type FROM agent_question_card WHERE id = $1`, f.autoCardID).
		Scan(&status, &byType); err != nil {
		t.Fatalf("read card after answer: %v", err)
	}
	if status != "answered" || byType != "member" {
		t.Fatalf("card = %q/%q, want answered/member (Owner answered it)", status, byType)
	}
}

// TestInteractions_SurfacesOfflineFloorAndValidatesTogether pins the settings
// surface and the validate-before-write rule: the reader gets the floor, and a
// bad offline value leaves the online value untouched.
func TestInteractions_SurfacesOfflineFloorAndValidatesTogether(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	wsID := dbfx.Insert(t, "workspace", testutil.Cols{
		"name":     "M-833 interactions",
		"slug":     "m833-interactions-" + strconv.Itoa(int(testUserID[0])),
		"settings": `{}`,
	})
	dbfx.Exec(t, `INSERT INTO member (workspace_id, user_id, role) VALUES ($1, $2, 'owner')`, wsID, testUserID)
	t.Cleanup(func() { testPool.Exec(t.Context(), `DELETE FROM workspace WHERE id = $1`, wsID) })

	req := newRequest(http.MethodGet, "/api/workspaces/"+wsID+"/interactions", nil)
	req.Header.Set("X-Workspace-ID", wsID)
	req.Header.Set("X-Actor-Source", "member")
	req = withURLParams(req, "id", wsID, "workspaceId", wsID)

	read := func() InteractionsResponse {
		t.Helper()
		w := testutil.Call(t, testHandler.GetInteractions, req).Want(http.StatusOK)
		var body InteractionsResponse
		w.JSON(&body)
		return body
	}

	if got := read().AskPlanOfflineTimeoutSeconds; got != askPlanOfflineTimeoutDefaultSeconds {
		t.Fatalf("default offline floor = %d, want %d", got, askPlanOfflineTimeoutDefaultSeconds)
	}

	// A bad offline value must be rejected without writing the online value.
	bad := newRequest(http.MethodPut, "/api/workspaces/"+wsID+"/interactions",
		map[string]any{"timeout_seconds": 900, "ask_plan_offline_timeout_seconds": 120})
	bad.Header.Set("X-Workspace-ID", wsID)
	bad.Header.Set("X-Actor-Source", "member")
	bad = withURLParams(bad, "id", wsID, "workspaceId", wsID)
	testutil.Call(t, testHandler.UpdateInteractions, bad).Want(http.StatusBadRequest)

	if stored := read().TimeoutSeconds; stored != interactionsDefaultTimeoutSeconds {
		t.Fatalf("online value = %d after a rejected write, want the default (not half-applied)", stored)
	}
	if stored := read().AskPlanOfflineTimeoutSeconds; stored != askPlanOfflineTimeoutDefaultSeconds {
		t.Fatalf("offline floor = %d after a rejected write, want the default", stored)
	}

	// A valid pair applies both.
	good := newRequest(http.MethodPut, "/api/workspaces/"+wsID+"/interactions",
		map[string]any{"timeout_seconds": 900, "ask_plan_offline_timeout_seconds": 420})
	good.Header.Set("X-Workspace-ID", wsID)
	good.Header.Set("X-Actor-Source", "member")
	good = withURLParams(good, "id", wsID, "workspaceId", wsID)
	testutil.Call(t, testHandler.UpdateInteractions, good).Want(http.StatusOK)

	after := read()
	if after.TimeoutSeconds != 900 || after.AskPlanOfflineTimeoutSeconds != 420 {
		t.Fatalf("after write = %+v, want 900 / 420", after)
	}
}
