package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-1230: a model-free Role has no runtime_id of its own. The asking agent on
// a comment question may be a Role whose runtime is supplied by tier
// resolution at enqueue time, so answering must start it instead of returning
// "the agent that asked cannot continue right now".
func TestCommentQuestionAnswerStartsRuntimeLessRole(t *testing.T) {
	fix := setupRoleRun(t, 2, false)
	issueID := fix.issueID
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, `DELETE FROM comment_delivery_obligation WHERE agent_id=$1`, fix.roleID)
		_, _ = testPool.Exec(ctx, `DELETE FROM comment WHERE issue_id=$1`, issueID)
		_, _ = testPool.Exec(ctx, testutil.DeleteTasksWhere(`issue_id=$1`), issueID)
	})

	questionID := dbfx.Comment(t, issueID, "The filter decides how the export is built.\n\n**Which orders should the export include?**", testutil.Cols{
		"author_type": "agent",
		"author_id":   fix.roleID,
	})
	dbfx.Exec(t, `UPDATE comment SET question = $2::jsonb WHERE id = $1`, questionID,
		`{"questions":[{"id":"scope","type":"single","title":"Which orders should the export include?","options":[{"id":"filtered","label":"Current filter","recommended":true},{"id":"all","label":"All orders"}],"allow_other":true}]}`)

	var answered AnswerCommentQuestionResponse
	answerQuestion(t, questionID, []map[string]any{
		{"question_id": "scope", "option_ids": []string{"filtered"}},
	}).Want(http.StatusCreated).JSON(&answered)

	var tierID, runtimeID string
	err := testPool.QueryRow(context.Background(),
		`SELECT COALESCE(tier_id::text, ''), COALESCE(runtime_id::text, '')
		 FROM agent_task_queue
		 WHERE issue_id = $1 AND agent_id = $2 AND trigger_comment_id = $3 AND status IN ('queued', 'dispatched')`,
		issueID, fix.roleID, answered.Answer.ID).Scan(&tierID, &runtimeID)
	if err != nil {
		t.Fatalf("answering a Role's question did not queue its run: %v", err)
	}
	if tierID != fix.tierA || runtimeID != fix.rtA {
		t.Fatalf("queued Role run tier=%q runtime=%q, want %q/%q", tierID, runtimeID, fix.tierA, fix.rtA)
	}
}

// M-1230: a doc comment mentioning a runtime-less Role must start its doc run
// and stamp the Role's tier/runtime. The handler guard and the task service
// both have to admit the Role or the mention is silently dropped.
func TestDocCommentMentionStartsRuntimeLessRole(t *testing.T) {
	fix := setupRoleRun(t, 2, false)
	doc := createDocForTest(t)
	t.Cleanup(func() {
		ctx := context.Background()
		_, _ = testPool.Exec(ctx, testutil.DeleteTasksWhere(`doc_id = $1`), doc.ID)
		_, _ = testPool.Exec(ctx, `DELETE FROM doc_comment WHERE doc_id = $1`, doc.ID)
	})

	content := "Please review this runbook. " + roleTierMention(t, fix, "")
	var created DocCommentResponse
	testutil.Call(t, testHandler.CreateDocComment,
		withURLParam(newRequest("POST", "/comments", map[string]any{"content": content}), "id", doc.ID)).
		Want(http.StatusCreated).JSON(&created)

	var tierID, runtimeID, status string
	var parked bool
	err := testPool.QueryRow(context.Background(),
		`SELECT COALESCE(tier_id::text, ''), COALESCE(runtime_id::text, ''), status, tier_parked
		 FROM agent_task_queue
		 WHERE doc_id = $1 AND agent_id = $2 AND doc_comment_id = $3`,
		doc.ID, fix.roleID, created.ID).Scan(&tierID, &runtimeID, &status, &parked)
	if err != nil {
		t.Fatalf("mentioning a Role in a doc comment did not queue its run: %v", err)
	}
	if tierID != fix.tierA || runtimeID != fix.rtA || status != "queued" || parked {
		t.Fatalf("queued doc Role run tier=%q runtime=%q status=%q parked=%v, want %q/%q queued false",
			tierID, runtimeID, status, parked, fix.tierA, fix.rtA)
	}
}

// M-1230: a decision response that hands an issue to a runtime-less Role (or
// to a squad whose leader is such a Role) must still prepare and enqueue the
// handoff task instead of failing transaction revalidation as a changed agent.
func TestDecisionResponseHandsOffToRuntimeLessRole(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	seedTestCatalog(t)

	for _, tc := range []struct {
		name  string
		squad bool
	}{
		{name: "role agent", squad: false},
		{name: "role squad leader", squad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := setupRoleRun(t, 2, false)
			project := deliveryProject(t, "M-1230 role decision "+roleTestName(""), fix.roleID)
			var squadID string
			if tc.squad {
				squadID = dbfx.Squad(t, "M-1230 role squad "+roleTestName(""), fix.roleID)
				workflow := projectWorkflowID(t, project)
				var original []byte
				dbfx.QueryRow(t, `SELECT steps FROM issue_workflow WHERE id=$1`, workflow).Scan(&original)
				t.Cleanup(func() {
					_, _ = testPool.Exec(context.Background(), `UPDATE issue_workflow SET steps=$1 WHERE id=$2`, original, workflow)
					_, _ = testPool.Exec(context.Background(), `DELETE FROM squad WHERE id=$1`, squadID)
				})
				dbfx.Exec(t, `UPDATE issue_workflow
					SET steps=(SELECT jsonb_agg(CASE WHEN step->>'status_key'='in_progress'
						THEN jsonb_set(step, '{handler}', jsonb_build_object('type','squad','id',$2::text))
						ELSE step END ORDER BY n)
						FROM jsonb_array_elements(steps) WITH ORDINALITY AS s(step,n))
					WHERE id=$1`, workflow, squadID)
			}

			issue := dbfx.Issue(t, "M-1230 role decision issue "+roleTestName(""), testutil.Cols{
				"project_id": project,
				"status":     "wait_for_decision",
			})
			t.Cleanup(func() {
				ctx := context.Background()
				for _, table := range []string{"issue_decision_record", "issue_decision_response", "comment", "agent_task_queue"} {
					_, _ = testPool.Exec(ctx, "DELETE FROM "+table+" WHERE issue_id=$1", issue)
				}
			})
			var revision int64
			var requestID string
			dbfx.QueryRow(t, "SELECT revision, gen_random_uuid()::text FROM issue WHERE id=$1", issue).Scan(&revision, &requestID)
			body := map[string]any{
				"client_request_id":       requestID,
				"expected_issue_revision": revision,
				"decision":                "Approve",
				"next_status":             "in_progress",
			}

			w := m209ReviewCall(testHandler, issue, body)
			if w.Code != http.StatusOK {
				t.Fatalf("decision response for Role handoff = %d: %s", w.Code, w.Body.String())
			}
			var receipt struct {
				TaskID *string `json:"task_id"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
				t.Fatalf("decode decision response receipt: %v", err)
			}
			if receipt.TaskID == nil {
				t.Fatal("decision response for Role handoff queued no task")
			}
			var tierID, runtimeID, agentID, gotSquad string
			var leader bool
			var parked bool
			if err := testPool.QueryRow(context.Background(),
				`SELECT COALESCE(tier_id::text, ''), COALESCE(runtime_id::text, ''), agent_id::text,
				        COALESCE(squad_id::text, ''), is_leader_task, tier_parked
				 FROM agent_task_queue WHERE id = $1`, *receipt.TaskID).
				Scan(&tierID, &runtimeID, &agentID, &gotSquad, &leader, &parked); err != nil {
				t.Fatalf("read queued Role handoff task: %v", err)
			}
			if agentID != fix.roleID || tierID != fix.tierA || runtimeID != fix.rtA || parked {
				t.Fatalf("queued handoff agent=%q tier=%q runtime=%q parked=%v, want %q/%q/%q false",
					agentID, tierID, runtimeID, parked, fix.roleID, fix.tierA, fix.rtA)
			}
			if tc.squad && (gotSquad != squadID || !leader) {
				t.Fatalf("squad handoff squad=%q leader=%v, want %q true", gotSquad, leader, squadID)
			}
			if !tc.squad && (gotSquad != "" || leader) {
				t.Fatalf("agent handoff unexpectedly carried squad=%q leader=%v", gotSquad, leader)
			}
		})
	}
}
