package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestOrchestratorWakeGateOffState(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })
	serve := func(flags *featureflag.Service) int {
		called = false
		rec := httptest.NewRecorder()
		h := &Handler{FeatureFlags: flags}
		h.RequireMmxOrchestratorWake(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/x", nil))
		return rec.Code
	}
	if code := serve(nil); code != http.StatusNotFound || called {
		t.Fatalf("nil flags: code=%d called=%v, want 404/false", code, called)
	}
	provider := featureflag.NewStaticProvider()
	hFlags := featureflag.NewService(provider)
	if code := serve(hFlags); code != http.StatusOK || !called {
		t.Fatalf("unset flag: code=%d called=%v, want 200/true", code, called)
	}
	provider.Set(featureflags.MmxOrchestratorWake, featureflag.Rule{Default: false})
	if code := serve(hFlags); code != http.StatusNotFound || called {
		t.Fatalf("off flag: code=%d called=%v, want 404/false", code, called)
	}
}

func TestOrchestratorWakeEndToEnd(t *testing.T) {
	if testHandler == nil || testPool == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()

	origFlags := testHandler.FeatureFlags
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxOrchestratorWake, featureflag.Rule{Default: true})
	testHandler.FeatureFlags = featureflag.NewService(provider)
	t.Cleanup(func() { testHandler.FeatureFlags = origFlags })

	// Build a chi router using the exact /{id} param name from server/cmd/server/router.go.
	router := chi.NewRouter()
	router.Route("/api/workspaces/{id}", func(r chi.Router) {
		testHandler.RegisterOrchestratorWakeRoutes(r)
	})

	doJSON := func(method, path string, body any, headers map[string]string) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		req := httptest.NewRequest(method, path, &buf)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	wsID := testWorkspaceID
	wsUUID := util.MustParseUUID(wsID)
	ownerHeaders := map[string]string{"X-User-ID": testUserID}

	// Create a secondary workspace to verify cross-workspace isolation.
	otherWsID := uuid.NewString()
	_, err := testPool.Exec(ctx, `
		INSERT INTO workspace (id, name, slug, issue_prefix)
		VALUES ($1, 'Other Wake WS', $2, 'OWK')
	`, otherWsID, "other-wake-"+otherWsID[:8])
	if err != nil {
		t.Fatalf("insert other workspace: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM workspace WHERE id = $1`, otherWsID)
	})

	// Create an agent in the other workspace and an issue in the other workspace.
	otherAgentID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent (id, workspace_id, name, runtime_mode, runtime_config, status, max_concurrent_tasks)
		VALUES ($1, $2, 'Other Agent', 'local', '{}', 'idle', 1)
	`, otherAgentID, otherWsID); err != nil {
		t.Fatalf("insert other agent: %v", err)
	}
	otherIssueID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO issue (id, workspace_id, number, title, status, creator_type, creator_id)
		VALUES ($1, $2, 1, 'Other Issue', 'todo', 'member', $3)
	`, otherIssueID, otherWsID, testUserID); err != nil {
		t.Fatalf("insert other issue: %v", err)
	}

	// Create a runtime and Orchestrator agent in the test workspace.
	runtimeID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_runtime (id, workspace_id, name, runtime_mode, provider, status, owner_id, daemon_id, visibility)
		VALUES ($1, $2, 'Wake Test Runtime', 'local', 'claude', 'online', $3, 'wake-test-daemon', 'private')
	`, runtimeID, wsID, testUserID); err != nil {
		t.Fatalf("insert runtime: %v", err)
	}
	orchAgentID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent (id, workspace_id, runtime_id, name, runtime_mode, runtime_config, status, max_concurrent_tasks, allow_human_triggered_admin, owner_id)
		VALUES ($1, $2, $3, 'Wake Orchestrator', 'local', '{}', 'idle', 1, true, $4)
	`, orchAgentID, wsID, runtimeID, testUserID); err != nil {
		t.Fatalf("insert orchestrator agent: %v", err)
	}
	workerAgentID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent (id, workspace_id, runtime_id, name, runtime_mode, runtime_config, status, max_concurrent_tasks, owner_id)
		VALUES ($1, $2, $3, 'Wake Worker', 'local', '{}', 'idle', 1, $4)
	`, workerAgentID, wsID, runtimeID, testUserID); err != nil {
		t.Fatalf("insert worker agent: %v", err)
	}

	// Fetch workspace issue_prefix and create 5 issues.
	var prefix string
	if err := testPool.QueryRow(ctx, `SELECT issue_prefix FROM workspace WHERE id = $1`, wsID).Scan(&prefix); err != nil {
		t.Fatalf("query workspace prefix: %v", err)
	}
	issueIDs := make([]string, 5)
	issueNums := make([]int, 5)
	for i := range issueIDs {
		id := uuid.NewString()
		var num int
		if err := testPool.QueryRow(ctx, `
			INSERT INTO issue (id, workspace_id, number, title, status, creator_type, creator_id)
			SELECT $1, $2, COALESCE(MAX(number), 0) + 1, $3, 'todo', 'member', $4
			FROM issue WHERE workspace_id = $2
			RETURNING number
		`, id, wsID, fmt.Sprintf("Wake Test Issue %d", i+1), testUserID).Scan(&num); err != nil {
			t.Fatalf("insert issue %d: %v", i, err)
		}
		issueIDs[i] = id
		issueNums[i] = num
	}

	t.Cleanup(func() {
		bg := context.Background()
		_, _ = testPool.Exec(bg, `DELETE FROM mmx_orchestrator_wake_delivery WHERE workspace_id = $1`, wsID)
		_, _ = testPool.Exec(bg, `DELETE FROM mmx_orchestrator_wake_batch WHERE workspace_id = $1`, wsID)
		_, _ = testPool.Exec(bg, `DELETE FROM mmx_orchestrator_wake_state WHERE workspace_id = $1`, wsID)
		_, _ = testPool.Exec(bg, `DELETE FROM mmx_orchestrator_config WHERE workspace_id = $1`, wsID)
		_, _ = testPool.Exec(bg, `DELETE FROM task_supplement_capability WHERE workspace_id = $1`, wsID)
		_, _ = testPool.Exec(bg, `DELETE FROM agent_task_queue WHERE agent_id IN ($1, $2)`, orchAgentID, workerAgentID)
		for _, id := range issueIDs {
			_, _ = testPool.Exec(bg, `DELETE FROM issue WHERE id = $1`, id)
		}
		_, _ = testPool.Exec(bg, `DELETE FROM agent WHERE id IN ($1, $2)`, orchAgentID, workerAgentID)
		_, _ = testPool.Exec(bg, `DELETE FROM agent_runtime WHERE id = $1`, runtimeID)
	})

	// 1. PutOrchestratorConfig rejects cross-workspace agent and accepts local agent.
	if rec := doJSON(http.MethodPut, "/api/workspaces/"+wsID+"/mmx/orchestrator-config", map[string]any{
		"orchestrator_agent_id": otherAgentID,
	}, ownerHeaders); rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-workspace orchestrator config: got %d (%s), want 400", rec.Code, rec.Body.String())
	}
	if rec := doJSON(http.MethodPut, "/api/workspaces/"+wsID+"/mmx/orchestrator-config", map[string]any{
		"orchestrator_agent_id": orchAgentID,
		"default_urgency":       "next_tick",
	}, ownerHeaders); rec.Code != http.StatusOK {
		t.Fatalf("valid orchestrator config: got %d (%s), want 200", rec.Code, rec.Body.String())
	}

	// 2. Cross-workspace issue UUID is rejected.
	if rec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
		"issue":     otherIssueID,
		"kind":      "urgent",
		"condition": "cross_ws",
		"urgency":   "now",
	}, ownerHeaders); rec.Code != http.StatusBadRequest {
		t.Fatalf("cross-workspace issue wake: got %d (%s), want 400", rec.Code, rec.Body.String())
	}

	// 3. 5 urgency='now' wakes (first using PREFIX-NUMBER) produce exactly 1 queued task.
	var firstTaskID string
	for i := 0; i < 5; i++ {
		ref := issueIDs[i]
		if i == 0 {
			ref = fmt.Sprintf("%s-%d", prefix, issueNums[i])
		}
		rec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
			"issue":     ref,
			"kind":      "urgent",
			"condition": fmt.Sprintf("cond_%d", i),
			"urgency":   "now",
			"note":      fmt.Sprintf("note %d", i),
		}, ownerHeaders)
		if rec.Code != http.StatusOK {
			t.Fatalf("wake %d (%s): got %d (%s), want 200", i, ref, rec.Code, rec.Body.String())
		}
		var res service.WakeOrchestratorResult
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode wake %d: %v", i, err)
		}
		if i == 0 {
			if res.Mode != "enqueued" || res.QueuedTaskID == "" {
				t.Fatalf("wake 0: got mode=%q task=%q, want enqueued", res.Mode, res.QueuedTaskID)
			}
			firstTaskID = res.QueuedTaskID
		} else {
			if res.Mode != "coalesced_queued" || res.QueuedTaskID != firstTaskID {
				t.Fatalf("wake %d: got mode=%q task=%q, want coalesced_queued/%s", i, res.Mode, res.QueuedTaskID, firstTaskID)
			}
		}
	}

	var queuedCount int
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM agent_task_queue WHERE agent_id = $1 AND status = 'queued'`, orchAgentID).Scan(&queuedCount); err != nil {
		t.Fatalf("count queued tasks: %v", err)
	}
	if queuedCount != 1 {
		t.Fatalf("queued task count = %d, want 1", queuedCount)
	}

	// 4. ResolveTaskScopeChecked resolves mmx_orchestrator_wake task workspace.
	var wakeTask db.AgentTaskQueue
	if err := testPool.QueryRow(ctx, `
		SELECT id, agent_id, runtime_id, status, context, originator_user_id
		FROM agent_task_queue WHERE id = $1
	`, firstTaskID).Scan(&wakeTask.ID, &wakeTask.AgentID, &wakeTask.RuntimeID, &wakeTask.Status, &wakeTask.Context, &wakeTask.OriginatorUserID); err != nil {
		t.Fatalf("load wake task: %v", err)
	}
	scope, err := testHandler.TaskService.ResolveTaskScopeChecked(ctx, wakeTask)
	if err != nil || scope.WorkspaceID != wsID {
		t.Fatalf("ResolveTaskScopeChecked: scope=%+v err=%v, want ws=%s", scope, err, wsID)
	}

	// 5. Worker task is forbidden from listing wake batch.
	workerTaskID := uuid.NewString()
	if _, err := testPool.Exec(ctx, `
		INSERT INTO agent_task_queue (id, agent_id, runtime_id, status, originator_user_id, accountable_user_id)
		VALUES ($1, $2, $3, 'running', $4, $4)
	`, workerTaskID, workerAgentID, runtimeID, testUserID); err != nil {
		t.Fatalf("insert worker task: %v", err)
	}
	if rec := doJSON(http.MethodGet, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake/batch", nil, map[string]string{
		"X-Task-ID": workerTaskID,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("worker list batch: got %d (%s), want 403", rec.Code, rec.Body.String())
	}

	// 6. Claim through the real daemon batch claim handler: task must survive
	// rejectClaimOnWorkspaceMismatch and carry WakeToolsMode + all 5 items.
	claimBody := map[string]any{
		"daemon_id":   "wake-test-daemon",
		"runtime_ids": []string{runtimeID},
		"max_tasks":   1,
	}
	claimRec := httptest.NewRecorder()
	testHandler.ClaimTasksByRuntime(claimRec, newOwnerDaemonRequest(http.MethodPost, "/api/daemon/tasks/claim", claimBody))
	if claimRec.Code != http.StatusOK {
		t.Fatalf("batch claim: got %d (%s), want 200", claimRec.Code, claimRec.Body.String())
	}
	var claimResp struct {
		Tasks []AgentTaskResponse `json:"tasks"`
	}
	if err := json.Unmarshal(claimRec.Body.Bytes(), &claimResp); err != nil {
		t.Fatalf("decode batch claim: %v", err)
	}
	if len(claimResp.Tasks) != 1 {
		var tStatus, tFail, rtStatus, rtVis, agStatus string
		var tCtx []byte
		_ = testPool.QueryRow(ctx, `
			SELECT atq.status, COALESCE(atq.failure_reason, ''), COALESCE(atq.context, '{}'::jsonb), r.status, r.visibility, a.status
			FROM agent_task_queue atq
			JOIN agent_runtime r ON r.id = atq.runtime_id
			JOIN agent a ON a.id = atq.agent_id
			WHERE atq.id = $1
		`, firstTaskID).Scan(&tStatus, &tFail, &tCtx, &rtStatus, &rtVis, &agStatus)
		t.Fatalf("batch claim returned %d tasks, want 1 (%s) [task=%s fail=%q ctx=%s rt=%s/%s agent=%s]",
			len(claimResp.Tasks), claimRec.Body.String(), tStatus, tFail, string(tCtx), rtStatus, rtVis, agStatus)
	}
	claimed := claimResp.Tasks[0]
	if claimed.ID != firstTaskID {
		t.Fatalf("claimed task id=%q, want %q", claimed.ID, firstTaskID)
	}
	if claimed.WorkspaceID != wsID {
		t.Fatalf("claimed workspace_id=%q, want %q", claimed.WorkspaceID, wsID)
	}
	if claimed.WakeToolsMode != "orchestrator" {
		t.Fatalf("claimed wake_tools_mode=%q, want orchestrator", claimed.WakeToolsMode)
	}
	if !strings.Contains(claimed.OrchestratorWakeBatch, "[ORCHESTRATOR WAKE BATCH] 5 item(s)") {
		t.Fatalf("unexpected claimed wake batch:\n%s", claimed.OrchestratorWakeBatch)
	}

	// 7. Repeat wake while item is 'delivering' resets it to 'pending' (no lost wake).
	if rec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
		"issue":     issueIDs[0],
		"kind":      "urgent",
		"condition": "cond_0",
		"urgency":   "now",
		"note":      "updated note",
	}, ownerHeaders); rec.Code != http.StatusOK {
		t.Fatalf("repeat wake during delivering: got %d (%s)", rec.Code, rec.Body.String())
	}
	var statusAfterRepeat string
	var coalesceCount int
	if err := testPool.QueryRow(ctx, `
		SELECT status, coalesce_count FROM mmx_orchestrator_wake_batch
		WHERE workspace_id = $1 AND issue_id = $2 AND condition = 'cond_0'
	`, wsID, issueIDs[0]).Scan(&statusAfterRepeat, &coalesceCount); err != nil {
		t.Fatalf("query repeat item: %v", err)
	}
	if statusAfterRepeat != service.WakeStatusPending || coalesceCount != 2 {
		t.Fatalf("repeat during delivering: status=%q coalesce=%d, want pending/2", statusAfterRepeat, coalesceCount)
	}

	// 8. Sweeper-style failure (direct DB status='failed', no settle hook):
	// next enqueue/drain must reconcile delivering items back to pending and redeliver.
	_, _ = testPool.Exec(ctx, `UPDATE agent_task_queue SET status = 'failed' WHERE id = $1`, firstTaskID)
	requeuedRec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
		"issue":     issueIDs[0],
		"kind":      "urgent",
		"condition": "cond_0",
		"urgency":   "now",
		"note":      "after sweeper fail",
	}, ownerHeaders)
	if requeuedRec.Code != http.StatusOK {
		t.Fatalf("wake after sweeper fail: got %d (%s)", requeuedRec.Code, requeuedRec.Body.String())
	}
	var requeuedRes service.WakeOrchestratorResult
	_ = json.Unmarshal(requeuedRec.Body.Bytes(), &requeuedRes)
	if requeuedRes.Mode != "enqueued" || requeuedRes.QueuedTaskID == "" {
		t.Fatalf("wake after sweeper fail: got mode=%q task=%q, want enqueued", requeuedRes.Mode, requeuedRes.QueuedTaskID)
	}
	requeuedID := util.MustParseUUID(requeuedRes.QueuedTaskID)
	var pendingCount int
	if err := testPool.QueryRow(ctx, `SELECT COUNT(*) FROM mmx_orchestrator_wake_batch WHERE workspace_id = $1 AND status = 'pending'`, wsID).Scan(&pendingCount); err != nil {
		t.Fatalf("count pending after sweeper fail: %v", err)
	}
	if pendingCount != 5 {
		t.Fatalf("pending count after sweeper fail = %d, want 5", pendingCount)
	}

	// 9. Defer -> repeat -> due -> drain must dedupe cleanly (single row, no unique violation).
	var oneItemID pgtype.UUID
	if err := testPool.QueryRow(ctx, `SELECT id FROM mmx_orchestrator_wake_batch WHERE workspace_id = $1 AND issue_id = $2 LIMIT 1`, wsID, issueIDs[1]).Scan(&oneItemID); err != nil {
		t.Fatalf("pick item: %v", err)
	}
	_, _ = testPool.Exec(ctx, `
		UPDATE mmx_orchestrator_wake_batch
		SET status = 'deferred', next_eligible_at = now() - interval '1 minute', delivery_id = NULL
		WHERE id = $1
	`, oneItemID)
	if rec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
		"issue":     issueIDs[1],
		"kind":      "urgent",
		"condition": "cond_1",
		"urgency":   "now",
		"note":      "repeat while deferred",
	}, ownerHeaders); rec.Code != http.StatusOK {
		t.Fatalf("repeat while deferred: got %d (%s)", rec.Code, rec.Body.String())
	}
	var cond1Rows int
	if err := testPool.QueryRow(ctx, `
		SELECT COUNT(*) FROM mmx_orchestrator_wake_batch
		WHERE workspace_id = $1 AND issue_id = $2 AND condition = 'cond_1'
	`, wsID, issueIDs[1]).Scan(&cond1Rows); err != nil {
		t.Fatalf("count cond_1 rows: %v", err)
	}
	if cond1Rows != 1 {
		t.Fatalf("cond_1 rows after defer+repeat = %d, want 1", cond1Rows)
	}
	drained, err := service.DrainPendingWakeBatchForClaim(ctx, testPool, wsUUID, requeuedID)
	if err != nil {
		t.Fatalf("drain after defer+repeat: %v", err)
	}
	if !strings.Contains(drained, "cond_1") {
		t.Fatalf("due deferred item missing from drain:\n%s", drained)
	}

	// 10. Running Orchestrator wake task with task-supplement-v1 routes new wake as supplement (0 new queued runs).
	_, _ = testPool.Exec(ctx, `UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1`, requeuedID)
	_, _ = testPool.Exec(ctx, `
		INSERT INTO task_supplement_capability (task_id, workspace_id, capability)
		VALUES ($1, $2, $3) ON CONFLICT (task_id) DO NOTHING
	`, requeuedID, wsID, protocol.DaemonCapabilityTaskSupplementV1)
	supRec := doJSON(http.MethodPost, "/api/workspaces/"+wsID+"/mmx/orchestrator-wake", map[string]any{
		"issue":     issueIDs[2],
		"kind":      "handoff",
		"condition": "sup_test",
		"urgency":   "now",
	}, ownerHeaders)
	if supRec.Code != http.StatusOK {
		t.Fatalf("supplement wake: got %d (%s)", supRec.Code, supRec.Body.String())
	}
	var supRes service.WakeOrchestratorResult
	_ = json.Unmarshal(supRec.Body.Bytes(), &supRes)
	if supRes.Mode != "supplement" || supRes.ActiveTaskID != requeuedRes.QueuedTaskID {
		t.Fatalf("supplement wake: got mode=%q active=%q, want supplement/%s", supRes.Mode, supRes.ActiveTaskID, requeuedRes.QueuedTaskID)
	}
}
