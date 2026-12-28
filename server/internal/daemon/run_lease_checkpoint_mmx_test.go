package daemon

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// resumableTestBackend takes no messages mid-turn. Its first turn runs until it
// is cancelled or told to finish; a resumed turn is scripted by onResume.
type resumableTestBackend struct {
	sessionID string
	openTool  bool
	finish    chan struct{}
	onResume  func(ctx context.Context, prompt string) agent.Result

	mu      sync.Mutex
	prompts []string
	resumes []string
}

func (b *resumableTestBackend) Execute(ctx context.Context, prompt string, opts agent.ExecOptions) (*agent.Session, error) {
	b.mu.Lock()
	b.prompts = append(b.prompts, prompt)
	b.resumes = append(b.resumes, opts.ResumeSessionID)
	first := len(b.prompts) == 1
	b.mu.Unlock()

	messages := make(chan agent.Message, 2)
	messages <- agent.Message{Type: agent.MessageStatus, SessionID: b.sessionID}
	if first && b.openTool {
		messages <- agent.Message{Type: agent.MessageToolUse, CallID: "c1", Tool: "bash"}
	}
	close(messages)
	results := make(chan agent.Result, 1)
	usage := map[string]agent.TokenUsage{"m": {InputTokens: 10}}
	go func() {
		var result agent.Result
		if first {
			select {
			case <-b.finish:
				result = agent.Result{Status: "completed"}
			case <-ctx.Done():
				result = agent.Result{Status: "cancelled"}
			}
		} else {
			result = b.onResume(ctx, prompt)
		}
		result.SessionID, result.Usage = b.sessionID, usage
		results <- result
	}()
	return &agent.Session{Messages: messages, Result: results}, nil
}

func (b *resumableTestBackend) turns() (prompts, resumes []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.prompts...), append([]string(nil), b.resumes...)
}

func runResumable(t *testing.T, d *Daemon, b *resumableTestBackend) *agent.Session {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	session, err := d.leaseBackend(b, "task-1", new(atomic.Int32), slog.Default()).
		Execute(ctx, "work", agent.ExecOptions{TaskToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	if session.Supplement != nil {
		t.Fatal("the daemon was offered a way to interrupt the turn")
	}
	go func() {
		for range session.Messages {
		}
	}()
	return session
}

func TestRunLeaseCheckpointResumesTheSession(t *testing.T) {
	setLease(t, "100ms", "2s")
	d := leaseTestDaemon(t)
	b := &resumableTestBackend{sessionID: "s1", finish: make(chan struct{})}
	b.onResume = func(_ context.Context, prompt string) agent.Result {
		match := leaseNoncePattern.FindStringSubmatch(prompt)
		if match == nil || extend(d, "tok", match[1], "still working") != 200 {
			return agent.Result{Status: "failed", Error: "could not extend"}
		}
		return agent.Result{Status: "completed", Output: "done"}
	}

	result := readResult(t, runResumable(t, d, b))

	if result.Status != "completed" || result.Output != "done" {
		t.Fatalf("result = %+v", result)
	}
	if _, resumes := b.turns(); len(resumes) != 2 || resumes[1] != "s1" {
		t.Fatalf("resumes = %q", resumes)
	}
	if got := result.Usage["m"].InputTokens; got != 20 {
		t.Fatalf("usage = %d, want both turns", got)
	}
}

func TestRunLeaseCheckpointStopsUnansweredRun(t *testing.T) {
	setLease(t, "100ms", "100ms")
	b := &resumableTestBackend{sessionID: "s1", finish: make(chan struct{})}
	b.onResume = func(ctx context.Context, _ string) agent.Result {
		<-ctx.Done()
		return agent.Result{Status: "cancelled"}
	}

	result := readResult(t, runResumable(t, leaseTestDaemon(t), b))

	if result.Status != runLeaseExpiredStatus || result.SessionID != "s1" {
		t.Fatalf("result = %+v", result)
	}
}

func TestRunLeaseCheckpointNeverInterruptsUnsafely(t *testing.T) {
	for name, b := range map[string]*resumableTestBackend{
		"no session id": {},
		"tool running":  {sessionID: "s1", openTool: true},
	} {
		t.Run(name, func(t *testing.T) {
			setLease(t, "20ms", "20ms")
			b.finish = make(chan struct{})
			session := runResumable(t, leaseTestDaemon(t), b)
			time.Sleep(200 * time.Millisecond)
			close(b.finish)

			if result := readResult(t, session); result.Status != "completed" {
				t.Fatalf("result = %+v", result)
			}
			if prompts, _ := b.turns(); len(prompts) != 1 {
				t.Fatalf("turns = %d, want 1", len(prompts))
			}
		})
	}
}
