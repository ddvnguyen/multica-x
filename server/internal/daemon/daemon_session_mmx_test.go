package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func TestFinalizeInitContextAndCursorMMX_EmptyMemoryGuard(t *testing.T) {
	t.Run("empty memoryBlock omits memory cursor key", func(t *testing.T) {
		p := &turnPromptContextMMX{
			memoryBlock: "",
		}
		task := Task{
			ID:                   "task-1",
			ContextComposerDelta: true,
		}
		var tr TaskResult
		p.finalizeInitContextAndCursorMMX(task, &initctx.Report{PrefixSHA: "abc"}, &tr)
		if _, exists := tr.ContextCursor["memory"]; exists {
			t.Fatalf("expected cursor[memory] to be omitted when memoryBlock is empty, got %q", tr.ContextCursor["memory"])
		}
		if len(tr.InitContext) == 0 {
			t.Fatal("expected InitContext to be marshaled")
		}
	})

	t.Run("non-empty memoryBlock records memory hash", func(t *testing.T) {
		const mem = "remember: keep tests minimal"
		p := &turnPromptContextMMX{
			memoryBlock: mem,
		}
		task := Task{
			ID:                   "task-2",
			ContextComposerDelta: true,
		}
		var tr TaskResult
		p.finalizeInitContextAndCursorMMX(task, &initctx.Report{PrefixSHA: "def"}, &tr)
		if got := tr.ContextCursor["memory"]; got != initctx.Hash(mem) {
			t.Fatalf("cursor[memory] = %q, want %q", got, initctx.Hash(mem))
		}
	})
}

func TestRecomputeDeltaModeMMX_EmptyMemoryNeverReused(t *testing.T) {
	task := Task{
		ID:                   "task-1",
		ContextComposerDelta: true,
		PriorSessionID:       "sess-1",
		ContextCursor:        map[string]string{"memory": initctx.Hash("")},
	}
	var opts []PromptOption
	p := &turnPromptContextMMX{
		memoryBlock: "",
	}
	p.recomputeDeltaModeMMX(task, &opts)
	if p.memoryPart.Reused {
		t.Fatal("expected memoryPart.Reused = false when memoryBlock is empty even if cursor holds empty hash")
	}

	const mem = "active memory block"
	task.ContextCursor = map[string]string{"memory": initctx.Hash(mem)}
	p.memoryBlock = mem
	p.recomputeDeltaModeMMX(task, &opts)
	if !p.memoryPart.Reused {
		t.Fatal("expected memoryPart.Reused = true when memoryBlock is non-empty and cursor matches")
	}
}

func TestFailTaskWithRetrySchedule_SendsInitContextMetadata(t *testing.T) {
	var got protocol.TaskFailRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL)
	initRaw := json.RawMessage(`{"prefix_sha256":"deadbeef","total_tokens":5000,"in_band":true}`)
	err := client.failTaskWithRetrySchedule(context.Background(), terminalTaskReport{
		taskID:            "task-123",
		errorMessage:      "timeout",
		failureReason:     "timeout",
		initContext:       initRaw,
		sessionStart:      "cold",
		model:             "gemini-helium-medium",
		lastContextTokens: 12345,
	}, nil)
	if err != nil {
		t.Fatalf("failTaskWithRetrySchedule: %v", err)
	}
	if got.SessionStart != "cold" {
		t.Fatalf("SessionStart = %q, want cold", got.SessionStart)
	}
	if got.Model != "gemini-helium-medium" {
		t.Fatalf("Model = %q, want gemini-helium-medium", got.Model)
	}
	if got.LastContextTokens != 12345 {
		t.Fatalf("LastContextTokens = %d, want 12345", got.LastContextTokens)
	}
	if string(got.InitContext) != string(initRaw) {
		t.Fatalf("InitContext = %s, want %s", got.InitContext, initRaw)
	}
}
