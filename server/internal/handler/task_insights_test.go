package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/multica-ai/multica/server/internal/middleware"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// stepTelemetryRequest builds the daemon-authenticated POST the daemon sends,
// with taskId bound as a chi URL param the way the router does in production.
func stepTelemetryRequest(taskID string, body any) *http.Request {
	req := testutil.JSONRequest(http.MethodPost,
		"/api/daemon/tasks/"+taskID+"/step-telemetry", body)
	req = testutil.WithURLParams(req, "taskId", taskID)
	// The fixture runtime's owner, as a real daemon authenticates.
	req.Header.Set("X-User-ID", testUserID)
	return req
}

// insightsRequest builds the user-authenticated GET the transcript dialog
// sends, with the workspace injected the way the router's middleware does.
func insightsRequest(t *testing.T, taskID string) *http.Request {
	t.Helper()
	req := testutil.JSONRequest(http.MethodGet, "/api/tasks/"+taskID+"/insights", nil)
	req = testutil.WithURLParams(req, "taskId", taskID)
	memberRow, err := testHandler.Queries.GetMemberByUserAndWorkspace(context.Background(), db.GetMemberByUserAndWorkspaceParams{
		UserID:      parseUUID(testUserID),
		WorkspaceID: parseUUID(testWorkspaceID),
	})
	if err != nil {
		t.Fatalf("load test member row: %v", err)
	}
	return req.WithContext(middleware.SetMemberContext(req.Context(), testWorkspaceID, memberRow))
}

func sampleStepTelemetry(stepIndex int32) map[string]any {
	return map[string]any{
		"step_index":     stepIndex,
		"event_kind":     "assistant",
		"model":          "claude-opus",
		"input_tokens":   100,
		"output_tokens":  20,
		"cache_read":     500,
		"cache_write":    50,
		"duration_ms":    1200,
		"context_tokens": 650,
		"metadata":       map[string]string{"session_id": "sess-1"},
	}
}

// TestReportStepTelemetryAssignsServerSideSeq pins the cold-retry fix: the
// daemon restarts step_index from 0 after a retry, so the server must assign
// seq itself. Two posts with the same step_index land as seq 1 and 2, and the
// client's step_index is preserved on each row.
func TestReportStepTelemetryAssignsServerSideSeq(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	taskID := seedBatchTask(t, "step-telemetry-seq")

	testutil.Call(t, testHandler.ReportStepTelemetry, stepTelemetryRequest(taskID, sampleStepTelemetry(0))).
		Want(http.StatusOK)
	testutil.Call(t, testHandler.ReportStepTelemetry, stepTelemetryRequest(taskID, sampleStepTelemetry(0))).
		Want(http.StatusOK)

	rows, err := testHandler.Queries.ListTaskStepTelemetry(ctx, parseUUID(taskID))
	if err != nil {
		t.Fatalf("list persisted step telemetry: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("persisted %d step telemetry rows, want 2", len(rows))
	}
	// Ordered by seq: the retry's step_index 0 must sort after the first row.
	if rows[0].Seq != 1 || rows[1].Seq != 2 {
		t.Fatalf("row seqs = %d, %d, want 1, 2", rows[0].Seq, rows[1].Seq)
	}
	for i, row := range rows {
		if row.StepIndex != 0 {
			t.Fatalf("row %d step_index = %d, want 0 (client value preserved)", i, row.StepIndex)
		}
		if row.Model.String != "claude-opus" || row.InputTokens != 100 || row.ContextTokens != 650 {
			t.Fatalf("row %d = %+v, want reported tokens", i, row)
		}
	}
}

func TestReportStepTelemetryRejectsMissingEventKind(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	taskID := seedBatchTask(t, "step-telemetry-invalid")
	body := sampleStepTelemetry(0)
	delete(body, "event_kind")
	testutil.Call(t, testHandler.ReportStepTelemetry, stepTelemetryRequest(taskID, body)).
		Want(http.StatusBadRequest)
}

// TestGetTaskInsightsFidelity pins the Tier-2a contract: telemetry rows mean
// tier2_step_usage, no rows mean tier1_estimated with an empty telemetry list.
func TestGetTaskInsightsFidelity(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	taskID := seedBatchTask(t, "task-insights")

	var empty TaskInsightsResponse
	testutil.Call(t, testHandler.GetTaskInsights, insightsRequest(t, taskID)).Want(http.StatusOK).JSON(&empty)
	if empty.Fidelity != "tier1_estimated" {
		t.Fatalf("fidelity without telemetry = %q, want tier1_estimated", empty.Fidelity)
	}
	if len(empty.Telemetry) != 0 {
		t.Fatalf("telemetry without rows has %d entries, want 0", len(empty.Telemetry))
	}

	testutil.Call(t, testHandler.ReportStepTelemetry, stepTelemetryRequest(taskID, sampleStepTelemetry(3))).
		Want(http.StatusOK)

	var got TaskInsightsResponse
	testutil.Call(t, testHandler.GetTaskInsights, insightsRequest(t, taskID)).Want(http.StatusOK).JSON(&got)
	if got.Fidelity != "tier2_step_usage" {
		t.Fatalf("fidelity with telemetry = %q, want tier2_step_usage", got.Fidelity)
	}
	if len(got.Telemetry) != 1 {
		t.Fatalf("telemetry has %d entries, want 1", len(got.Telemetry))
	}
	entry := got.Telemetry[0]
	if entry.StepIndex != 3 || entry.Model != "claude-opus" || entry.InputTokens != 100 {
		t.Fatalf("telemetry entry = %+v, want reported values", entry)
	}
	if got.Summary.TotalSteps != 1 || got.Summary.TotalInputTokens != 100 || got.Summary.MaxContextTokens != 650 {
		t.Fatalf("summary = %+v, want totals from the one row", got.Summary)
	}
	if len(got.Summary.ModelsUsed) != 1 || got.Summary.ModelsUsed[0] != "claude-opus" {
		t.Fatalf("models_used = %v, want [claude-opus]", got.Summary.ModelsUsed)
	}
}

// TestReportTaskMessagesPersistsOriginalOutputBytes pins the truncation-size
// plumbing: a truncated tool_result keeps its pre-truncation byte count, and
// an unmeasured output stays NULL rather than collapsing into zero.
func TestReportTaskMessagesPersistsOriginalOutputBytes(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	ctx := context.Background()
	taskID := seedBatchTask(t, "original-output-bytes")

	testutil.Call(t, testHandler.ReportTaskMessages, batchMessagesRequest(t, taskID, []any{
		map[string]any{
			"seq": 1, "type": "tool_result", "tool": "bash",
			"output": "truncated preview", "output_truncated": true, "original_output_bytes": 12345,
		},
		map[string]any{
			"seq": 2, "type": "tool_result", "tool": "bash",
			"output": "full output", "output_truncated": false,
		},
	})).Want(http.StatusOK)

	stored, err := testHandler.Queries.ListTaskMessages(ctx, parseUUID(taskID))
	if err != nil {
		t.Fatalf("list persisted task messages: %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("persisted %d task messages, want 2", len(stored))
	}
	if !stored[0].OriginalOutputBytes.Valid || stored[0].OriginalOutputBytes.Int32 != 12345 {
		t.Fatalf("truncated row original_output_bytes = %+v, want 12345", stored[0].OriginalOutputBytes)
	}
	if stored[1].OriginalOutputBytes.Valid {
		t.Fatalf("unmeasured row original_output_bytes = %+v, want NULL", stored[1].OriginalOutputBytes)
	}

	// The reader surface must carry the byte count through to the client.
	payload := taskMessageToPayload(stored[0], taskID, "issue-1")
	if payload.OriginalOutputBytes != 12345 {
		t.Fatalf("payload original_output_bytes = %d, want 12345", payload.OriginalOutputBytes)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if decoded["original_output_bytes"] != float64(12345) {
		t.Fatalf("payload JSON original_output_bytes = %v, want 12345", decoded["original_output_bytes"])
	}
}
