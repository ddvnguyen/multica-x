package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

// M-928: answering a question card / applying a plan verdict settles the
// parked task terminal. The resume keeps rerun_of_task_id lineage, but sweeps
// must read zero active human waits once the resume is enqueued.
func TestAskPlanResumeSettlesParkedTask(t *testing.T) {
	ctx := context.Background()
	f, _, issue, agent := wakeFixture(t)
	f.Cleanup(t, "DELETE FROM agent_question_card WHERE issue_id=$1", util.UUIDToString(issue))

	var runtimeID string
	f.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id=$1`, agent).Scan(&runtimeID)

	park := func() string {
		t.Helper()
		// Each resume occupies the issue+agent pending slot, so a previous
		// subtest's resume would absorb this park's handoff through the
		// M-500 attach path instead of a fresh resume. Start clean.
		f.Exec(t, "DELETE FROM agent_task_queue WHERE issue_id=$1", util.UUIDToString(issue))
		task := f.Insert(t, "agent_task_queue", testutil.Cols{
			"issue_id":   util.UUIDToString(issue),
			"agent_id":   agent,
			"runtime_id": runtimeID,
			"status":     "running",
		})
		return task
	}

	t.Run("answer settles the parked task completed", func(t *testing.T) {
		taskID := park()
		task, err := f.q.GetAgentTask(ctx, parseTestUUID(t, taskID))
		if err != nil {
			t.Fatalf("load running task: %v", err)
		}
		card, err := f.svc.TaskSvc.CreateQuestionCard(ctx, task, parseTestUUID(t, f.WorkspaceID),
			"ctx", json.RawMessage(`[{"prompt":"Pick a day","options":[{"label":"Thursday"},{"label":"Friday"}]}]`), "wait", nil)
		if err != nil {
			t.Fatalf("create question card: %v", err)
		}
		parked, err := f.svc.TaskSvc.BlockTaskForAskPlan(ctx, task.ID, EvidenceQuestionAnswer, card.ID, WaitReasonAskPlan)
		if err != nil {
			t.Fatalf("block task for ask: %v", err)
		}
		_, resume, err := f.svc.TaskSvc.AnswerQuestionCard(ctx, card.ID, parseTestUUID(t, f.WorkspaceID),
			parseTestUUID(t, f.UserID), AnsweredByMember, json.RawMessage(`[{"selected":[0],"text":""}]`))
		if err != nil {
			t.Fatalf("AnswerQuestionCard: %v", err)
		}
		if resume == nil || util.UUIDToString(resume.RerunOfTaskID) != util.UUIDToString(parked.ID) {
			t.Fatalf("resume rerun_of_task_id = %v, want parked %v", resume, parked.ID)
		}
		settled, err := f.q.GetAgentTask(ctx, parked.ID)
		if err != nil {
			t.Fatalf("load settled task: %v", err)
		}
		if settled.Status != "completed" || !settled.CompletedAt.Valid {
			t.Fatalf("parked task = %q completed_at valid=%v, want completed with a timestamp", settled.Status, settled.CompletedAt.Valid)
		}
		if settled.WaitReason.Valid {
			t.Fatalf("parked wait_reason = %q, want cleared", settled.WaitReason.String)
		}
		if got := f.Count(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id=$1 AND status='blocked' AND wait_reason='awaiting human answer'`, util.UUIDToString(issue)); got != 0 {
			t.Fatalf("live human waits = %d, want 0", got)
		}
	})

	t.Run("plan cancel verdict settles the parked task completed", func(t *testing.T) {
		taskID := park()
		task, err := f.q.GetAgentTask(ctx, parseTestUUID(t, taskID))
		if err != nil {
			t.Fatalf("load running task: %v", err)
		}
		planID := f.Insert(t, "agent_plan", testutil.Cols{
			"workspace_id":       f.WorkspaceID,
			"issue_id":           util.UUIDToString(issue),
			"task_id":            taskID,
			"agent_id":           agent,
			"title":              "settle test plan",
			"status":             "in_review",
			"revision":           1,
			"submitted_revision": 1,
		})
		if _, err := f.svc.TaskSvc.BlockTaskForAskPlan(ctx, task.ID, EvidencePlanVerdict, parseTestUUID(t, planID), WaitReasonAskPlan); err != nil {
			t.Fatalf("block task for plan: %v", err)
		}
		_, resume, _, err := f.svc.TaskSvc.ReviewPlan(ctx, parseTestUUID(t, planID), parseTestUUID(t, f.WorkspaceID),
			parseTestUUID(t, f.UserID), 1, "cancel", json.RawMessage(`[]`), "")
		if err != nil {
			t.Fatalf("ReviewPlan cancel: %v", err)
		}
		if resume == nil || util.UUIDToString(resume.RerunOfTaskID) != taskID {
			t.Fatalf("resume rerun_of_task_id = %v, want parked %s", resume, taskID)
		}
		settled, err := f.q.GetAgentTask(ctx, parseTestUUID(t, taskID))
		if err != nil {
			t.Fatalf("load settled task: %v", err)
		}
		if settled.Status != "completed" || !settled.CompletedAt.Valid {
			t.Fatalf("parked task = %q completed_at valid=%v, want completed with a timestamp", settled.Status, settled.CompletedAt.Valid)
		}
	})
}
