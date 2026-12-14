package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func TestOpenCodeMCPNamesInCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		code     string
		expected []string
	}{
		{name: "empty string returns nil", code: "", expected: nil},
		{
			name:     "single MCP call",
			code:     `await tools.multica.ask({question: "test"})`,
			expected: []string{"multica.ask"},
		},
		{
			name:     "multiple different MCP calls",
			code:     `await tools.multica.ask({question: "test"}); await tools.moct.memory_search({q: "foo"})`,
			expected: []string{"multica.ask", "moct.memory_search"},
		},
		{
			name:     "duplicate MCP calls are deduped",
			code:     `await tools.multica.ask({question: "a"}); await tools.multica.ask({question: "b"})`,
			expected: []string{"multica.ask"},
		},
		{
			name:     "no MCP calls in plain shell command",
			code:     `ls -la && cat README.md`,
			expected: nil,
		},
		{
			name:     "MCP call mixed with shell commands",
			code:     `echo "hello"; await tools.multica.plan({action: "create"}); echo "world"`,
			expected: []string{"multica.plan"},
		},
		{
			name:     "complex MCP calls with various servers",
			code:     `await tools.multica.ask({q: "1"}); await tools.moct.memory_note({title: "x"}); await tools.github.pr({id: "y"})`,
			expected: []string{"multica.ask", "moct.memory_note", "github.pr"},
		},
		{
			name:     "underscore in tool name",
			code:     `await tools.moct.memory_search({q: "test"})`,
			expected: []string{"moct.memory_search"},
		},
		{
			name:     "tool name with numbers",
			code:     `await tools.api2.call_v2({data: "x"})`,
			expected: []string{"api2.call_v2"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := opencodeMCPNamesInCommand(tt.code)
			if len(got) != len(tt.expected) {
				t.Fatalf("expected %d names, got %d: %v", len(tt.expected), len(got), got)
			}
			for i, exp := range tt.expected {
				if got[i] != exp {
					t.Errorf("expected [%d] = %q, got %q", i, exp, got[i])
				}
			}
		})
	}
}

func TestExecuteCodeFromInput(t *testing.T) {
	t.Parallel()

	if got := executeCodeFromInput(nil); got != "" {
		t.Fatalf("nil input = %q, want empty", got)
	}
	// OpenCode 2.x CodeMode sends the code under "code".
	if got := executeCodeFromInput(map[string]any{"code": "await tools.multica.ask({})"}); got != "await tools.multica.ask({})" {
		t.Fatalf("code key = %q", got)
	}
	// Older/other shapes use "command".
	if got := executeCodeFromInput(map[string]any{"command": "await tools.moct.memory_search({})"}); got != "await tools.moct.memory_search({})" {
		t.Fatalf("command fallback = %q", got)
	}
	if got := executeCodeFromInput(map[string]any{"description": "no code"}); got != "" {
		t.Fatalf("missing code keys = %q, want empty", got)
	}
}

func TestToolUseLogLine(t *testing.T) {
	t.Parallel()

	if got := toolUseLogLine(3, "shell", map[string]any{"command": `await tools.multica.ask({})`}); got != "tool #3: shell" {
		t.Fatalf("non-execute tool line = %q", got)
	}
	if got := toolUseLogLine(4, "execute", map[string]any{"code": `await tools.multica.ask({}); await tools.moct.memory_note({})`}); got != "tool #4: execute mcp=multica.ask,moct.memory_note" {
		t.Fatalf("execute MCP line = %q", got)
	}
	if got := toolUseLogLine(5, "execute", map[string]any{"code": `ls -la`}); got != "tool #5: execute" {
		t.Fatalf("execute without MCP = %q", got)
	}
	if got := toolUseLogLine(6, "execute", nil); got != "tool #6: execute" {
		t.Fatalf("execute with nil input = %q", got)
	}
}

// recordingHandler keeps the rendered log messages so a test can assert on the
// exact line the daemon emitted.
type recordingHandler struct {
	mu    sync.Mutex
	lines []string
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.lines = append(h.lines, r.Message)
	h.mu.Unlock()
	return nil
}

func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingHandler) hasLineContaining(substr string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, line := range h.lines {
		if strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

// opencodeExecuteBackend emits one opencode CodeMode `execute` tool call whose
// payload uses the production shape (`code`, not `command`) and then completes.
type opencodeExecuteBackend struct {
	input map[string]any
}

func (b opencodeExecuteBackend) Execute(context.Context, string, agent.ExecOptions) (*agent.Session, error) {
	messages := make(chan agent.Message, 2)
	results := make(chan agent.Result, 1)
	messages <- agent.Message{Type: agent.MessageText, Content: "thinking"}
	messages <- agent.Message{Type: agent.MessageToolUse, Tool: "execute", CallID: "call-1", Input: b.input}
	close(messages)
	results <- agent.Result{Status: "completed", Output: "done"}
	close(results)
	return &agent.Session{Messages: messages, Result: results}, nil
}

// TestExecuteAndDrainLogsOpenCodeMCPCalls is the production-path check: an
// opencode `execute` call carrying `code` must log its MCP tool as a countable
// mcp=<server>.<tool> token instead of a bare `execute`.
func TestExecuteAndDrainLogsOpenCodeMCPCalls(t *testing.T) {
	t.Parallel()

	rec := &recordingHandler{}
	d := newTestDaemon(t)

	backend := opencodeExecuteBackend{input: map[string]any{
		"code": `const r = await tools.multica.ask({question: "ship it?"}); await tools.moct.memory_note({title: "t"}); return r`,
	}}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	result, _, err := d.executeAndDrain(ctx, backend, "test", agent.ExecOptions{}, slog.New(rec), "opencode-mcp-log", "", new(atomic.Int32), false)
	if err != nil {
		t.Fatalf("executeAndDrain: %v", err)
	}
	if result.Status != "completed" {
		t.Fatalf("status = %q, want completed", result.Status)
	}
	if !rec.hasLineContaining("tool #1: execute mcp=multica.ask,moct.memory_note") {
		t.Fatalf("missing countable MCP log line, got: %v", rec.lines)
	}
}
