package handler

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestBuildClaimedTaskResponseDeliversTierStampedTaskAfterRebind pins the
// M-351 delivery gate: a task carrying a tier stamp resolved its runtime at
// enqueue, so the agent's current single runtime must not refuse delivery —
// while a plain (unstamped) task on a rebound agent still fails with
// error_agent_runtime_changed. Owner and visibility checks are unchanged.
func TestBuildClaimedTaskResponseDeliversTierStampedTaskAfterRebind(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	oldRuntimeID := createClaimReclaimRuntime(t, ctx, "Tier delivery old runtime")
	newRuntimeID := createClaimReclaimRuntime(t, ctx, "Tier delivery new runtime")
	agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, oldRuntimeID, "Tier delivery agent")

	// Stamp the task as tier-resolved (M-351): runtime + model override + tier.
	var tierID string
	dbfx.QueryRow(t, `
		INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled)
		VALUES ($1, 'tier-delivery-probe', 0, $2, 'codebuddy', 'tier-probe-model', 1, true)
		RETURNING id
	`, testWorkspaceID, newRuntimeID).Scan(&tierID)
	t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM model_tier WHERE id = $1`, tierID) })

	taskID := seedQueuedIssueTask(t, ctx, agentID, newRuntimeID, issueID)
	dbfx.Exec(t, `UPDATE agent_task_queue SET model_override = 'tier-probe-model', tier_id = $1 WHERE id = $2`, tierID, taskID)
	// The claim-time rebind reject exempts use_tiers agents, so the flag
	// must be on before claiming — same as a real tier agent.
	dbfx.Exec(t, `UPDATE agent SET use_tiers = true WHERE id = $1`, agentID)
	dbfx.Exec(t, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, agentID, tierID)

	task, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, parseUUID(newRuntimeID))
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}
	if task == nil || uuidToString(task.ID) != taskID {
		t.Fatalf("claimed task = %+v, want %s", task, taskID)
	}
	// Agent stays bound to the OLD runtime: without the tier carve-out the
	// delivery gate would refuse with error_agent_runtime_changed.

	runtime, err := testHandler.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{
		ID:          parseUUID(newRuntimeID),
		WorkspaceID: parseUUID(testWorkspaceID),
	})
	if err != nil {
		t.Fatalf("load new runtime: %v", err)
	}
	req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+newRuntimeID+"/tasks/claim", nil)
	_, _, _, _, _, failure := testHandler.buildClaimedTaskResponse(
		req, task, runtime, newRuntimeID, testWorkspaceID,
	)
	if failure != nil {
		t.Fatalf("tier-stamped delivery failed: %+v (want success)", failure)
	}
}

// TestBuildClaimedTaskResponseMergesTierCustomArgs pins the M-800 merge: a
// tier-stamped task on an antigravity claim runtime launches with the agent's
// own args followed by the tier's custom_args, while a tier carrying
// custom_args on a non-antigravity runtime launches exactly as today (no
// silent --agent leak onto the wrong CLI).
func TestBuildClaimedTaskResponseMergesTierCustomArgs(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		provider string
		want     []string
	}{
		{"antigravity merges tier args", "antigravity", []string{"--agent", "codemode-dev"}},
		{"other provider keeps launch unchanged", "codebuddy", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtimeID := dbfx.Runtime(t, "Tier custom_args "+tc.provider+" runtime", testutil.Cols{"provider": tc.provider})
			agentID, issueID := createClaimReclaimAgentAndIssue(t, ctx, runtimeID, "Tier custom_args "+tc.provider+" agent")
			var tierID string
			dbfx.QueryRow(t, `
				INSERT INTO model_tier (workspace_id, name, idx, runtime_id, provider, model, provider_slots, enabled, custom_args)
				VALUES ($1, $2, 0, $3, $4, 'tier-probe-model', 1, true, '["--agent","codemode-dev"]')
				RETURNING id
			`, testWorkspaceID, "tier-custom-args-"+tc.provider, runtimeID, tc.provider).Scan(&tierID)
			t.Cleanup(func() { testPool.Exec(ctx, `DELETE FROM model_tier WHERE id = $1`, tierID) })

			taskID := seedQueuedIssueTask(t, ctx, agentID, runtimeID, issueID)
			dbfx.Exec(t, `UPDATE agent_task_queue SET tier_id = $1 WHERE id = $2`, tierID, taskID)
			dbfx.Exec(t, `UPDATE agent SET use_tiers = true WHERE id = $1`, agentID)
			dbfx.Exec(t, `INSERT INTO agent_tier (agent_id, tier_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, agentID, tierID)

			task, err := testHandler.TaskService.ClaimTaskForRuntime(ctx, parseUUID(runtimeID))
			if err != nil {
				t.Fatalf("claim task: %v", err)
			}
			runtime, err := testHandler.Queries.GetAgentRuntimeForWorkspace(ctx, db.GetAgentRuntimeForWorkspaceParams{
				ID:          parseUUID(runtimeID),
				WorkspaceID: parseUUID(testWorkspaceID),
			})
			if err != nil {
				t.Fatalf("load runtime: %v", err)
			}
			req := newOwnerDaemonRequest(http.MethodPost, "/api/daemon/runtimes/"+runtimeID+"/tasks/claim", nil)
			resp, _, _, _, _, failure := testHandler.buildClaimedTaskResponse(
				req, task, runtime, runtimeID, testWorkspaceID,
			)
			if failure != nil {
				t.Fatalf("tier-stamped delivery failed: %+v (want success)", failure)
			}
			if !reflect.DeepEqual(resp.Agent.CustomArgs, tc.want) {
				t.Fatalf("custom_args = %q, want %q", resp.Agent.CustomArgs, tc.want)
			}
		})
	}
}
