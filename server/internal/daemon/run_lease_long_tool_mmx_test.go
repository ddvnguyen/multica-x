package daemon

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// Claude claims the notice at PreToolUse; the model reads it only after the tool returns.
type longToolBackend struct{}

func (longToolBackend) Execute(ctx context.Context, _ string, _ agent.ExecOptions) (*agent.Session, error) {
	messages := make(chan agent.Message, 2)
	results := make(chan agent.Result, 1)
	messages <- agent.Message{Type: agent.MessageToolUse, Tool: "Bash", CallID: "c1"}
	go func() {
		defer close(messages)
		select {
		case <-time.After(400 * time.Millisecond): // tool runs past the grace window
			messages <- agent.Message{Type: agent.MessageToolResult, Tool: "Bash", CallID: "c1"}
			results <- agent.Result{Status: "completed"}
		case <-ctx.Done():
			results <- agent.Result{Status: "aborted"}
		}
	}()
	return &agent.Session{Messages: messages, Result: results,
		SupplementReady: func() bool { return true },
		Supplement:      func(context.Context, string, string) (*agent.SupplementResult, error) { return nil, nil },
	}, nil
}

func TestRunLeaseSparesALongToolCall(t *testing.T) {
	setLease(t, "20ms", "50ms")
	d := taskSupplementTestDaemon(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	result, _, err := d.executeAndDrain(t.Context(), longToolBackend{}, "work",
		agent.ExecOptions{EnableTaskSupplement: true}, d.logger, "task-1", "", new(atomic.Int32), false)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" {
		t.Fatalf("status = %q: run stopped while its tool was still running", result.Status)
	}
}
