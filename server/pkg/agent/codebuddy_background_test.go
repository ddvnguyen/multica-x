package agent

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// codebuddyBgEnvLastValue mirrors os/exec's case-insensitive, last-wins env
// dedup so these assertions hold on Windows as well as Unix.
func codebuddyBgEnvLastValue(env []string, key string) (string, bool) {
	value := ""
	found := false
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(k, key) {
			value = v
			found = true
		}
	}
	return value, found
}

func TestCodebuddyBackgroundTaskEventLifecycle(t *testing.T) {
	t.Parallel()

	b := &codebuddyBackend{}
	active := make(map[string]struct{})
	var output strings.Builder
	ch := make(chan Message, 8)

	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_started", TaskID: "task-1",
	}, active, &output, ch)
	if _, ok := active["task-1"]; !ok {
		t.Fatalf("task_started did not add the task to active: %v", active)
	}

	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_notification", TaskID: "task-1",
		TaskOutput: "task-1 output",
	}, active, &output, ch)
	if len(active) != 0 {
		t.Fatalf("task_notification left active tasks: %v", active)
	}
	if got := output.String(); got != "task-1 output" {
		t.Fatalf("output builder = %q, want %q", got, "task-1 output")
	}
	select {
	case msg := <-ch:
		if msg.Type != MessageText || msg.Content != "task-1 output" {
			t.Fatalf("notification message = %+v, want MessageText with task-1 output", msg)
		}
	default:
		t.Fatal("task_notification did not send a MessageText")
	}
	if len(ch) != 0 {
		t.Fatalf("task_notification sent %d extra messages", len(ch))
	}

	// A second notification for the same task does not duplicate the task in
	// active: the id was already deleted and is never re-registered.
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_notification", TaskID: "task-1",
		TaskOutput: "task-1 output",
	}, active, &output, ch)
	if len(active) != 0 {
		t.Fatalf("duplicate notification re-registered the task: %v", active)
	}
	// handleBackgroundTaskEvent has no notification-level dedupe: it forwards
	// each notification's text again. Pin that behavior here so a future
	// change to dedupe is visible rather than silently altering the deliverable.
	if got, want := output.String(), "task-1 output\n\ntask-1 output"; got != want {
		t.Fatalf("output after duplicate notification = %q, want %q", got, want)
	}
	if len(ch) != 1 {
		t.Fatalf("duplicate notification left %d messages on the channel, want 1", len(ch))
	}

	// A second task's output is separated by a blank line.
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_started", TaskID: "task-2",
	}, active, &output, ch)
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_notification", TaskID: "task-2",
		TaskOutput: "task-2 output",
	}, active, &output, ch)
	if got, want := output.String(), "task-1 output\n\ntask-1 output\n\ntask-2 output"; got != want {
		t.Fatalf("output builder = %q, want %q", got, want)
	}

	// task_updated with a terminal status closes the task; a non-terminal
	// status leaves it active.
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_started", TaskID: "task-3",
	}, active, &output, ch)
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_updated", TaskID: "task-3", Status: "running",
	}, active, &output, ch)
	if _, ok := active["task-3"]; !ok {
		t.Fatal("non-terminal task_updated removed an active task")
	}
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_updated", TaskID: "task-3", Status: "completed",
	}, active, &output, ch)
	if _, ok := active["task-3"]; ok {
		t.Fatal("terminal task_updated left the task active")
	}

	// An empty task_id falls back to tool_use_id for both start and close.
	clear(active)
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_started", ToolUseID: "tool-1",
	}, active, &output, ch)
	if _, ok := active["tool-1"]; !ok {
		t.Fatalf("task_started did not fall back to tool_use_id: %v", active)
	}
	b.handleBackgroundTaskEvent(codebuddySDKMessage{
		Type: "system", Subtype: "task_notification", ToolUseID: "tool-1",
		Message: json.RawMessage(`"fallback done"`),
	}, active, &output, ch)
	if len(active) != 0 {
		t.Fatalf("task_notification did not fall back to tool_use_id: %v", active)
	}
	if got := output.String(); !strings.HasSuffix(got, "\n\nfallback done") {
		t.Fatalf("output builder = %q, want fallback done appended", got)
	}
	if len(ch) != 3 {
		t.Fatalf("channel has %d messages after three notifications, want 3", len(ch))
	}
}

func TestCodebuddyBackgroundTaskStatusIsTerminal(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status string
		want   bool
	}{
		{status: "completed", want: true},
		{status: "complete", want: true},
		{status: "failed", want: true},
		{status: "error", want: true},
		{status: "stopped", want: true},
		{status: "cancelled", want: true},
		{status: "canceled", want: true},
		{status: " COMPLETED ", want: true},
		{status: "running", want: false},
		{status: "pending", want: false},
		{status: "in_progress", want: false},
		{status: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			if got := codebuddyTaskStatusIsTerminal(tt.status); got != tt.want {
				t.Fatalf("codebuddyTaskStatusIsTerminal(%q) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

func TestCodebuddyBackgroundTaskTextFallbackOrder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		msg  codebuddySDKMessage
		want string
	}{
		{
			name: "output wins",
			msg: codebuddySDKMessage{
				TaskOutput: "out", Message: json.RawMessage(`"msg"`), ResultText: "res",
			},
			want: "out",
		},
		{
			name: "message before result",
			msg: codebuddySDKMessage{
				Message: json.RawMessage(`"msg"`), ResultText: "res",
			},
			want: "msg",
		},
		{
			name: "message content blocks",
			msg: codebuddySDKMessage{
				Message: json.RawMessage(`{"content":[{"type":"text","text":"msg"}]}`),
			},
			want: "msg",
		},
		{
			name: "result fallback",
			msg:  codebuddySDKMessage{ResultText: "res"},
			want: "res",
		},
		{
			name: "blank output is skipped",
			msg: codebuddySDKMessage{
				TaskOutput: " \n", Message: json.RawMessage(`"msg"`),
			},
			want: "msg",
		},
		{name: "nothing", msg: codebuddySDKMessage{}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := codebuddyBackgroundTaskText(tt.msg); got != tt.want {
				t.Fatalf("codebuddyBackgroundTaskText(%+v) = %q, want %q", tt.msg, got, tt.want)
			}
		})
	}
}

// These env tests deliberately do not call t.Parallel: t.Setenv is forbidden
// in parallel tests and would leak the rollback switch across cases.

func TestCodebuddyBackgroundTasksDisabledWhenUnset(t *testing.T) {
	key := MulticaCodebuddyDisableBackgroundTasksEnv
	original, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, original)
		} else {
			_ = os.Unsetenv(key)
		}
	})

	if codebuddyBackgroundTasksDisabled() {
		t.Fatalf("%s unset must not disable background tasks", key)
	}
}

func TestCodebuddyBackgroundTasksDisabledEnvValues(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{value: "", want: false},
		{value: "0", want: false},
		{value: "false", want: false},
		{value: "FALSE", want: false},
		{value: "off", want: false},
		{value: " off ", want: false},
		{value: "1", want: true},
		{value: "TRUE", want: true},
		{value: "yes", want: true},
		{value: "on", want: true},
		{value: " on ", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			t.Setenv(MulticaCodebuddyDisableBackgroundTasksEnv, tt.value)
			if got := codebuddyBackgroundTasksDisabled(); got != tt.want {
				t.Fatalf("codebuddyBackgroundTasksDisabled() with %q = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestCodebuddyBackgroundTasksEnvBuilder(t *testing.T) {
	key := MulticaCodebuddyDisableBackgroundTasksEnv
	original, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, original)
		} else {
			_ = os.Unsetenv(key)
		}
	})

	// Default: the CLI's headless kill switch is not forced, but the always-on
	// port and shell auto-background entries are present.
	env := buildCodebuddyEnv(map[string]string{"FOO": "bar"})
	if _, found := codebuddyBgEnvLastValue(env, codebuddyDisableBackgroundTasksEnv); found {
		t.Fatalf("%s present without the rollback env: %v", codebuddyDisableBackgroundTasksEnv, env)
	}
	if got, found := codebuddyBgEnvLastValue(env, codebuddyInternalPortEnv); !found || got != "0" {
		t.Fatalf("%s = (%q, %v), want (0, true)", codebuddyInternalPortEnv, got, found)
	}
	if got, found := codebuddyBgEnvLastValue(env, codebuddyDisableBashAutoBackgroundEnv); !found || got != "1" {
		t.Fatalf("%s = (%q, %v), want (1, true)", codebuddyDisableBashAutoBackgroundEnv, got, found)
	}

	// A non-truthy rollback value must not force the kill switch either.
	t.Setenv(key, "0")
	env = buildCodebuddyEnv(map[string]string{"FOO": "bar"})
	if _, found := codebuddyBgEnvLastValue(env, codebuddyDisableBackgroundTasksEnv); found {
		t.Fatalf("%s present with a false rollback env: %v", codebuddyDisableBackgroundTasksEnv, env)
	}

	// Opting into the rollback forces the kill switch for the child process.
	t.Setenv(key, "1")
	env = buildCodebuddyEnv(map[string]string{codebuddyDisableBackgroundTasksEnv: "0"})
	if got, found := codebuddyBgEnvLastValue(env, codebuddyDisableBackgroundTasksEnv); !found || got != "1" {
		t.Fatalf("%s = (%q, %v), want (1, true) even with a caller override",
			codebuddyDisableBackgroundTasksEnv, got, found)
	}
	if got, found := codebuddyBgEnvLastValue(env, codebuddyInternalPortEnv); !found || got != "0" {
		t.Fatalf("%s = (%q, %v), want (0, true)", codebuddyInternalPortEnv, got, found)
	}
	if got, found := codebuddyBgEnvLastValue(env, codebuddyDisableBashAutoBackgroundEnv); !found || got != "1" {
		t.Fatalf("%s = (%q, %v), want (1, true)", codebuddyDisableBashAutoBackgroundEnv, got, found)
	}
}
