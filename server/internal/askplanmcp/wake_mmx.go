package askplanmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// WakeToolsModeEnv controls which M-1208 wake MCP tools are exposed:
//   - "worker": adds wake_orchestrator (alongside ask/plan/report_issue)
//   - "orchestrator": adds orchestrator_wake_batch (and omits ask/plan when MULTICA_NO_ISSUE_TOOLS=1)
//   - "" / "none": no wake tools
const WakeToolsModeEnv = "MULTICA_WAKE_TOOLS"

// NoIssueToolsEnv suppresses issue-only ask/plan tools when askplan-mcp is
// mounted on a non-issue Orchestrator run_only/wake task.
const NoIssueToolsEnv = "MULTICA_NO_ISSUE_TOOLS"

func wakeToolsMode() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv(WakeToolsModeEnv)))
}

func noIssueTools() bool {
	return strings.TrimSpace(os.Getenv(NoIssueToolsEnv)) == "1"
}

func (s *Server) wakeAwareTools() []map[string]any {
	var tools []map[string]any
	if !noIssueTools() {
		tools = append(tools, toolDescriptors()...)
	}
	switch wakeToolsMode() {
	case "worker":
		tools = append(tools, wakeOrchestratorToolDescriptor())
	case "orchestrator":
		tools = append(tools, orchestratorWakeBatchToolDescriptor())
	}
	return tools
}

func wakeOrchestratorToolDescriptor() map[string]any {
	return map[string]any{
		"name":        "wake_orchestrator",
		"description": "Register a coalesced wake request with the workspace Orchestrator instead of creating an issue_wakeup directly. Multiple calls are batched into one event and injected via supplement when Orchestrator is running, or coalesced into at most 1 queued wake run.",
		"inputSchema": map[string]any{
			"type":     "object",
			"required": []string{"issue", "kind", "condition"},
			"properties": map[string]any{
				"issue":        map[string]any{"type": "string", "description": "Issue UUID or identifier (e.g. M-1208)."},
				"kind":         map[string]any{"type": "string", "enum": []string{"check_condition", "handoff", "blocked", "urgent"}},
				"condition":    map[string]any{"type": "string", "description": "Dedupe condition key for this issue (e.g. pr_ci_green, blocked_on_owner)."},
				"target_agent": map[string]any{"type": "string", "description": "Optional target agent UUID."},
				"timeout_min":  map[string]any{"type": "integer", "minimum": 1, "description": "Optional timeout in minutes (default 60)."},
				"urgency":      map[string]any{"type": "string", "enum": []string{"next_tick", "now"}, "description": "next_tick (default) buffers until the next L1 tick; now wakes Orchestrator immediately."},
				"note":         map[string]any{"type": "string", "description": "Short context note for Orchestrator."},
			},
		},
	}
}

func orchestratorWakeBatchToolDescriptor() map[string]any {
	return map[string]any{
		"name":        "orchestrator_wake_batch",
		"description": "Orchestrator-only tool to list, ack, defer, or escalate coalesced wake batch items.",
		"inputSchema": map[string]any{
			"type":     "object",
			"required": []string{"action"},
			"properties": map[string]any{
				"action":        map[string]any{"type": "string", "enum": []string{"list", "ack", "defer", "escalate"}},
				"item_ids":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Wake batch item UUIDs (required for ack/defer/escalate)."},
				"defer_minutes": map[string]any{"type": "integer", "minimum": 1, "description": "Minutes to defer items (for defer, default 60)."},
				"status":        map[string]any{"type": "string", "description": "Comma-separated status filter (for list)."},
				"note":          map[string]any{"type": "string", "description": "Optional reason/note."},
			},
		},
	}
}

func (s *Server) wakeOrchestrator(ctx context.Context, raw json.RawMessage) (string, error) {
	if wakeToolsMode() != "worker" {
		return "", errors.New("wake_orchestrator is only available on worker runs with mmx_orchestrator_wake enabled")
	}
	if err := s.notConfigured(); err != nil {
		return "", err
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid wake_orchestrator arguments: %w", err)
	}
	path := fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake", s.scope.WorkspaceID)
	status, body, err := s.client.do(ctx, "POST", path, args)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", httpError(status, body)
	}
	return string(body), nil
}

func (s *Server) orchestratorWakeBatch(ctx context.Context, raw json.RawMessage) (string, error) {
	if wakeToolsMode() != "orchestrator" {
		return "", errors.New("orchestrator_wake_batch is only available on Orchestrator runs")
	}
	if err := s.notConfigured(); err != nil {
		return "", err
	}
	var args struct {
		Action       string   `json:"action"`
		ItemIDs      []string `json:"item_ids"`
		DeferMinutes int      `json:"defer_minutes"`
		Status       string   `json:"status"`
		Note         string   `json:"note"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid orchestrator_wake_batch arguments: %w", err)
	}
	action := strings.TrimSpace(args.Action)
	if action == "list" {
		path := fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake/batch", s.scope.WorkspaceID)
		if args.Status != "" {
			path += "?status=" + strings.TrimSpace(args.Status)
		}
		status, body, err := s.client.do(ctx, "GET", path, nil)
		if err != nil {
			return "", err
		}
		if status < 200 || status >= 300 {
			return "", httpError(status, body)
		}
		return string(body), nil
	}
	path := fmt.Sprintf("/api/workspaces/%s/mmx/orchestrator-wake/batch/%s", s.scope.WorkspaceID, action)
	status, body, err := s.client.do(ctx, "POST", path, map[string]any{
		"item_ids":      args.ItemIDs,
		"defer_minutes": args.DeferMinutes,
		"note":          args.Note,
	})
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", httpError(status, body)
	}
	return string(body), nil
}
