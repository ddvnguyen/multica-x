package daemon

// Checkpoint delivery for the run lease (M-1192). Fork-owned.
//
// Some runtimes cannot take a message mid-turn (codebuddy, Freebuff Native,
// legacy opencode, and any run that did not negotiate additional messages). For
// those the notice is delivered by interrupting the turn and resuming the same
// session with the notice as its prompt. checkpointRun presents the turns as one
// agent.Session, so the supervisor treats both kinds of delivery alike.
//
// A turn is interrupted only once the runtime has revealed its session id and no
// tool is running. A runtime that never reveals one is never interrupted.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// checkpointDrainLimit bounds the wait for a finished turn to close its
// message stream.
const checkpointDrainLimit = 5 * time.Second

type checkpointRequest struct {
	prompt string
	done   chan error
}

type checkpointRun struct {
	backend agent.Backend
	opts    agent.ExecOptions
	log     *slog.Logger

	messages chan agent.Message
	requests chan checkpointRequest
	ended    chan struct{}

	mu        sync.Mutex
	current   *agent.Session
	sessionID string
	open      map[string]string // call ID -> tool, for calls without a result
	usage     map[string]agent.TokenUsage
	steps     int // step telemetry recorded by earlier turns
	nextSteps int
}

func newCheckpointRun(backend agent.Backend, opts agent.ExecOptions, log *slog.Logger) *checkpointRun {
	return &checkpointRun{
		backend:  backend,
		opts:     opts,
		log:      log,
		messages: make(chan agent.Message, 256),
		requests: make(chan checkpointRequest),
		ended:    make(chan struct{}),
		open:     map[string]string{},
	}
}

// turnOptions returns the options for one turn, with usage and step telemetry
// continuing from the turns before it.
func (c *checkpointRun) turnOptions(sessionID string) agent.ExecOptions {
	opts := c.opts
	if sessionID != "" {
		opts.ResumeSessionID = sessionID
		opts.ResumeExpected = true
		opts.ForkParent, opts.Seed, opts.FreshFallbackPrompt, opts.ResumeContinuityNotice = "", "", "", ""
	}
	if report := c.opts.OnUsage; report != nil {
		opts.OnUsage = func(u map[string]agent.TokenUsage) {
			c.mu.Lock()
			total := addUsage(c.usage, u)
			c.mu.Unlock()
			report(total)
		}
	}
	if report := c.opts.OnStepTelemetry; report != nil {
		opts.OnStepTelemetry = func(step agent.StepTelemetry) {
			c.mu.Lock()
			step.StepIndex += c.steps
			c.nextSteps = max(c.nextSteps, step.StepIndex+1)
			c.mu.Unlock()
			report(step)
		}
	}
	return opts
}

// session wraps the already started first turn. cancelFirst ends that turn only.
func (c *checkpointRun) session(ctx context.Context, first *agent.Session, cancelFirst context.CancelFunc) *agent.Session {
	c.current = first
	results := make(chan agent.Result, 1)
	go func() {
		result, ok := c.run(ctx, first, cancelFirst)
		close(c.ended)
		close(c.messages)
		// A result the runtime never handed over stays that way: the daemon
		// treats it as unsettled.
		if ok {
			results <- result
		}
		close(results)
	}()

	out := *first
	out.Messages, out.Result = c.messages, results
	out.SupplementReady = c.ready
	out.Supplement = c.supplement
	// The daemon's probes must follow whichever turn is live.
	if first.ToolActivity != nil {
		out.ToolActivity = func() (int32, time.Duration) { return c.turn().ToolActivity() }
	}
	if first.SleepActivity != nil {
		out.SleepActivity = func() (time.Duration, time.Duration, bool) { return c.turn().SleepActivity() }
	}
	if first.InterruptBackgroundTools != nil {
		out.InterruptBackgroundTools = func() bool { return c.turn().InterruptBackgroundTools() }
	}
	if first.TerminalObserved != nil {
		out.TerminalObserved = func() bool { return c.turn().TerminalObserved() }
	}
	return &out
}

func (c *checkpointRun) turn() *agent.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *checkpointRun) ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID != "" && len(c.open) == 0
}

// supplement asks the run loop to interrupt the turn and resume it with text.
func (c *checkpointRun) supplement(ctx context.Context, text, _ string) (*agent.SupplementResult, error) {
	req := checkpointRequest{
		prompt: "Your previous turn was paused at the end of its time slice; nothing was lost. " +
			"If the task is unfinished, your first action must be the `task extend` command below; then continue where you left off. " + text,
		done: make(chan error, 1),
	}
	select {
	case c.requests <- req:
		return &agent.SupplementResult{Done: req.done}, nil
	case <-c.ended:
		return nil, agent.ErrSupplementTurnEnded
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// run drives turns until one ends on its own or the run is stopped.
func (c *checkpointRun) run(ctx context.Context, turn *agent.Session, cancel context.CancelFunc) (agent.Result, bool) {
	var total agent.Result
	turns := 0
	for {
		result, ok, pending := c.drive(ctx, turn, cancel)
		if !ok {
			if pending != nil {
				pending.done <- agent.ErrSupplementTurnEnded
			}
			return total, false
		}
		if turns > 0 {
			// The daemon's fresh-session fallback is for the run's own resume,
			// not for a checkpoint: it would redo the work from the start.
			result.ResumeRejected, result.ResumeRejectedTransient = false, false
			result = mergeTurnResults(total, result)
		}
		total = result
		turns++
		if pending == nil {
			return total, true
		}
		// A turn that finished, or could not be cleaned up, is not resumed.
		if ctx.Err() != nil || total.Status == "completed" ||
			total.Status == "cleanup_unconfirmed" || total.Status == "cleanup_blocked" {
			pending.done <- agent.ErrSupplementTurnEnded
			return total, true
		}

		c.mu.Lock()
		if total.SessionID != "" {
			c.sessionID = total.SessionID
		}
		sessionID := c.sessionID
		c.usage = total.Usage
		c.steps = c.nextSteps
		c.mu.Unlock()

		var turnCtx context.Context
		turnCtx, cancel = context.WithCancel(ctx)
		// Only an interrupt cancels a turn early: cancelling a finished one
		// would cut short the runtime's own cleanup.
		context.AfterFunc(ctx, cancel)
		next, err := c.backend.Execute(turnCtx, pending.prompt, c.turnOptions(sessionID))
		if err == nil && (next == nil || next.Result == nil) {
			err = errors.New("the runtime returned no session")
		}
		if err != nil {
			cancel()
			pending.done <- err
			total.Status = "failed"
			total.Error = fmt.Sprintf("run lease: could not resume after the checkpoint: %v", err)
			total.SessionID = sessionID
			return total, true
		}
		c.mu.Lock()
		c.current = next
		c.mu.Unlock()
		turn = next
		c.log.Info("run lease: resumed the session at a checkpoint", "session_id", sessionID)
		pending.done <- nil
	}
}

// drive forwards one turn's messages and returns its result, together with the
// checkpoint request that interrupted it, if any.
func (c *checkpointRun) drive(ctx context.Context, turn *agent.Session, cancel context.CancelFunc) (agent.Result, bool, *checkpointRequest) {
	messages := turn.Messages
	var pending *checkpointRequest
	for {
		select {
		case message, ok := <-messages:
			if !ok {
				messages = nil
				continue
			}
			c.forward(ctx, message)
		case result, ok := <-turn.Result:
			c.drain(ctx, messages)
			if pending != nil {
				c.closeOpenCalls(ctx)
			}
			return result, ok, pending
		case req := <-c.requests:
			if pending != nil || !c.ready() {
				req.done <- errors.New("a tool is running")
				continue
			}
			pending = &req
			cancel()
		}
	}
}

func (c *checkpointRun) drain(ctx context.Context, messages <-chan agent.Message) {
	if messages == nil {
		return
	}
	limit := time.After(checkpointDrainLimit)
	for {
		select {
		case message, ok := <-messages:
			if !ok {
				return
			}
			c.forward(ctx, message)
		case <-limit:
			return
		}
	}
}

func (c *checkpointRun) forward(ctx context.Context, message agent.Message) {
	c.mu.Lock()
	if message.SessionID != "" {
		c.sessionID = message.SessionID
	}
	switch {
	case message.Type == agent.MessageToolUse && message.CallID != "":
		c.open[message.CallID] = message.Tool
	case message.Type == agent.MessageToolResult:
		delete(c.open, message.CallID)
	}
	c.mu.Unlock()
	select {
	case c.messages <- message:
	case <-ctx.Done():
	}
}

// closeOpenCalls reports a result for calls the interrupt cut off, so the
// daemon does not count them as running for the rest of the run.
func (c *checkpointRun) closeOpenCalls(ctx context.Context) {
	c.mu.Lock()
	open := c.open
	c.open = map[string]string{}
	c.mu.Unlock()
	for callID, tool := range open {
		c.forward(ctx, agent.Message{
			Type: agent.MessageToolResult, CallID: callID, Tool: tool,
			Output: "interrupted at the run lease checkpoint",
		})
	}
}

func addUsage(a, b map[string]agent.TokenUsage) map[string]agent.TokenUsage {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	sum := make(map[string]agent.TokenUsage, len(a)+len(b))
	for _, usage := range []map[string]agent.TokenUsage{a, b} {
		for model, u := range usage {
			t := sum[model]
			t.InputTokens += u.InputTokens
			t.OutputTokens += u.OutputTokens
			t.CacheReadTokens += u.CacheReadTokens
			t.CacheWriteTokens += u.CacheWriteTokens
			t.CostUSDTicks += u.CostUSDTicks
			sum[model] = t
		}
	}
	return sum
}

// mergeTurnResults folds a resumed turn into the turns before it: the outcome
// is the latest one, the accounting covers all of them.
func mergeTurnResults(before, latest agent.Result) agent.Result {
	latest.Usage = addUsage(before.Usage, latest.Usage)
	latest.DurationMs += before.DurationMs
	if before.FirstPromptTokens > 0 {
		latest.FirstPromptTokens = before.FirstPromptTokens
	}
	if latest.SessionID == "" {
		latest.SessionID = before.SessionID
	}
	latest.NoToolCallsStarted = latest.NoToolCallsStarted && before.NoToolCallsStarted
	latest.ContextCompacted = latest.ContextCompacted || before.ContextCompacted
	latest.DshForkUsed = latest.DshForkUsed || before.DshForkUsed
	return latest
}
