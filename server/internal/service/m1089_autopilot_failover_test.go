package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
)

func TestM1089AutopilotFailoverRunNotFailed(t *testing.T) {
	fx, owner := newPrincipalFixture(t)
	agentID := fx.privateAgentOwnedBy(t, owner, "ap-agent")
	autopilotID, triggerID := fx.autopilotWithTrigger(t, agentID, owner, owner)
	fx.Insert(t, "autopilot_rule_version", testutil.Cols{
		"autopilot_id": autopilotID, "workspace_id": fx.WorkspaceID,
		"published_by_type": "member", "published_by_id": owner,
	})
	issueID := fx.Issue(t, "ap issue", testutil.Cols{
		"assignee_type": "agent", "assignee_id": agentID,
		"origin_type": "autopilot", "origin_id": autopilotID,
		"status": "in_progress",
	})
	runID := fx.Insert(t, "autopilot_run", testutil.Cols{
		"autopilot_id": autopilotID, "trigger_id": triggerID,
		"issue_id": issueID, "source": "schedule", "status": "running",
	})
	ctx := context.Background()
	var runtimeID string
	fx.QueryRow(t, `SELECT runtime_id::text FROM agent WHERE id=$1`, agentID).Scan(&runtimeID)
	sup := map[string]any{"failover_superseded_by_task_id": "replacement"}
	sb, _ := json.Marshal(sup)
	taskID := fx.Insert(t, "agent_task_queue", testutil.Cols{
		"issue_id":         issueID,
		"agent_id":         agentID,
		"runtime_id":       runtimeID,
		"status":           "failed",
		"autopilot_run_id": runID,
		"context":          string(sb),
	})
	_ = taskID
	task, err := fx.q.GetAgentTask(ctx, util.MustParseUUID(taskID))
	if err != nil {
		t.Fatal(err)
	}
	fx.svc.SyncRunFromTask(ctx, task)
	run, err := fx.q.GetAutopilotRun(ctx, util.MustParseUUID(runID))
	if err != nil {
		t.Fatal(err)
	}
	if run.Status == "failed" {
		t.Fatalf("run marked failed despite superseded marker: %s", run.Status)
	}
	_ = pgtype.UUID{}
}
