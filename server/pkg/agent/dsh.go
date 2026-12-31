package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	dshProfile = "multica"
	// DshProtocolVersion is the DSH stdio protocol this backend speaks. Exported
	// because the daemon's profile probe accepts or rejects a runtime profile on
	// this exact number, and a second copy of it there is a copy that can drift.
	DshProtocolVersion = 1
	dshCancelGrace     = 3 * time.Second
	dshTerminateGrace  = 2 * time.Second
	// dshForkReadyTimeout bounds how long a seeded run waits for the bridge's
	// ready frame before falling back to a plain resume (S3-B2/M-138). A
	// bridge emits ready before it reads anything, so the normal case is
	// milliseconds; the bound only protects a hung or ancient binary from
	// stalling the run.
	dshForkReadyTimeout = 15 * time.Second
	// dshInboxAckTimeout bounds how long a steer/queue waits for the bridge's
	// inbox_state answer. The bridge answers synchronously while dispatching
	// the command, so silence past this bound means it never took the message.
	dshInboxAckTimeout = 2 * time.Second
	// dshModelsTimeout bounds the `dsh --profile ... --list-models` probe
	// (M-1154). A wedged binary hung before the handshake and parked task
	// startup with no timeout and no process-tree kill; the bound plus the
	// watchdog goroutine below guarantees the probe always terminates.
	dshModelsTimeout = 30 * time.Second
)

// ErrDshInboxUnconfirmed reports a steer/queue the bridge never answered with
// an inbox_state frame. The message may or may not have reached the agent, so
// the daemon settles it as failed (inbox_unconfirmed) and leaves the retry to
// the human rather than claiming a delivery nobody confirmed.
var ErrDshInboxUnconfirmed = errors.New("dsh bridge did not confirm the message with inbox_state")

// dshBackend drives the Multica DSH bundle over its versioned JSONL
// stdio protocol. The adapter is intentionally independent of ACP: DSH owns
// the agent loop, session store, model catalog, tools, and MCP clients, while
// this package only translates those events into Multica's Backend contract.
type dshBackend struct {
	cfg Config
}

type dshModelSelection struct {
	Provider        string `json:"provider"`
	ID              string `json:"id"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

type dshMCPServer struct {
	Name              string            `json:"name"`
	Transport         string            `json:"transport"`
	Command           string            `json:"command,omitempty"`
	Args              []string          `json:"args,omitempty"`
	Env               map[string]string `json:"env,omitempty"`
	Cwd               string            `json:"cwd,omitempty"`
	URL               string            `json:"url,omitempty"`
	Headers           map[string]string `json:"headers,omitempty"`
	ToolCallTimeoutMS int               `json:"tool_call_timeout_ms,omitempty"`
}

type dshExecuteCommand struct {
	Version         int    `json:"v"`
	Type            string `json:"type"`
	RequestID       string `json:"request_id"`
	Cwd             string `json:"cwd"`
	Prompt          string `json:"prompt"`
	ResumeSessionID string `json:"resume_session_id,omitempty"`
	// ForkParent and Seed are the S3-B2 seeded start. Both are additive at
	// protocol v1 and sent only after the bridge advertises `fork` on its ready
	// frame; a bridge that does not gets the plain resume above instead.
	ForkParent      string             `json:"fork_parent,omitempty"`
	Seed            string             `json:"seed,omitempty"`
	Model           *dshModelSelection `json:"model,omitempty"`
	ReasoningEffort string             `json:"reasoning_effort,omitempty"`
	MCPServers      []dshMCPServer     `json:"mcp_servers"`
}

// dshDegradeForkToResume turns a seeded start into the plain resume every
// pre-S3-B2 run sent: the parent becomes the session to continue and the seed
// is dropped. Used wherever the fork cannot be gated on a ready frame.
func dshDegradeForkToResume(command *dshExecuteCommand) {
	command.ResumeSessionID = command.ForkParent
	command.ForkParent, command.Seed = "", ""
}

type dshCancelCommand struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
}

type dshSteerCommand struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Message   string `json:"message"`
}

type dshQueueCommand struct {
	Version   int    `json:"v"`
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Message   string `json:"message"`
}

// dshSummarizeCommand asks the bridge to compact one idle session with dsh's
// own compaction seam and return the summary (S3-B1). It is a FIRST command —
// an alternative to `execute` on a fresh stdio process — because the session's
// run has already ended and its process with it; the daemon's per-session
// cache clock invokes this only when it fires. Additive at protocol v1: a
// bridge that predates it never advertises the `summarize` capability, and the
// daemon never sends the command without it.
type dshSummarizeCommand struct {
	Version   int                `json:"v"`
	Type      string             `json:"type"`
	RequestID string             `json:"request_id"`
	SessionID string             `json:"session_id"`
	Model     *dshModelSelection `json:"model,omitempty"`
	// MaxTokens asks the bridge to reject a summary above this size. Sent only
	// to a bridge that advertised `summarize_max_tokens`: its strict command
	// parser rejects fields it does not know.
	MaxTokens int64 `json:"max_tokens,omitempty"`
}

type dshWireError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// dshQuestionOption is one selectable answer offered by an ask/plan question.
type dshQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// dshQuestionIntent is the plan-review presentation intent the bridge passes
// through from dsh's user-questions seam: a question tagged `plan-review` IS
// a plan submission, `Approve` names the option that approves it, and the
// question's detail carries the plan markdown (M-109).
type dshQuestionIntent struct {
	Kind    string `json:"kind"`
	Approve string `json:"approve,omitempty"`
	CallID  string `json:"callId,omitempty"`
}

// dshQuestion is one question of an outbound `question` frame — the wire
// shape mirrors dsh's AskUserQuestionItem (deepseek-harness
// packages/interaction/user-questions).
type dshQuestion struct {
	ID          string              `json:"id"`
	Question    string              `json:"question"`
	Detail      string              `json:"detail,omitempty"`
	Header      string              `json:"header,omitempty"`
	Options     []dshQuestionOption `json:"options,omitempty"`
	MultiSelect bool                `json:"multiSelect,omitempty"`
	Intent      *dshQuestionIntent  `json:"intent,omitempty"`
}

// dshCapabilitiesFrame is the capability advertisement on the bridge's
// `ready` frame. Only `questions` is read today; the rest of the bridge's
// advertisement (resume, cancel, models, …) is implicit in protocol v1.
type dshCapabilitiesFrame struct {
	Questions bool `json:"questions,omitempty"`
	Steer     bool `json:"steer,omitempty"`
	Queue     bool `json:"queue,omitempty"`
	Summarize bool `json:"summarize,omitempty"`
	// SummarizeMaxTokens advertises summarize.max_tokens: the bridge enforces
	// the budget and answers DSH_SUMMARY_OVER_CAP instead of a summary.
	SummarizeMaxTokens bool `json:"summarize_max_tokens,omitempty"`
	// Fork advertises execute.fork_parent + seed (S3-B2/M-138). Absent on
	// every bridge that predates it, which keeps the daemon on the resume path.
	Fork bool `json:"fork,omitempty"`
}

// dshAnswerItem is one question's answer in an outbound `answer` command.
// `Selected` carries chosen option labels; `Custom` carries free text (the
// human's own words when they did not pick an offered option).
type dshAnswerItem struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

// dshAnswerCommand is the daemon→bridge reply that resolves a parked ask.
// Additive at protocol v1: a bridge that predates it never emits `question`,
// so this is only ever written after the bridge advertised `questions`.
type dshAnswerCommand struct {
	Version   int             `json:"v"`
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	CallID    string          `json:"call_id"`
	Answers   []dshAnswerItem `json:"answers"`
}

type dshFrame struct {
	Version          int                   `json:"v"`
	Type             string                `json:"type"`
	Runtime          string                `json:"runtime,omitempty"`
	ProtocolVersion  int                   `json:"protocol_version,omitempty"`
	RequestID        string                `json:"request_id,omitempty"`
	SessionID        string                `json:"session_id,omitempty"`
	Resumed          bool                  `json:"resumed,omitempty"`
	Content          string                `json:"content,omitempty"`
	Summary          string                `json:"summary,omitempty"`
	SummaryTokens    int64                 `json:"summary_tokens,omitempty"`
	CallID           string                `json:"call_id,omitempty"`
	Name             string                `json:"name,omitempty"`
	Arguments        string                `json:"arguments,omitempty"`
	Output           string                `json:"output,omitempty"`
	IsError          bool                  `json:"is_error,omitempty"`
	Provider         string                `json:"provider,omitempty"`
	Model            string                `json:"model,omitempty"`
	InputTokens      int64                 `json:"input_tokens,omitempty"`
	OutputTokens     int64                 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64                 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64                 `json:"cache_write_tokens,omitempty"`
	Status           string                `json:"status,omitempty"`
	StopReason       string                `json:"stop_reason,omitempty"`
	ResumeRejected   bool                  `json:"resume_rejected,omitempty"`
	Error            *dshWireError         `json:"error,omitempty"`
	Code             string                `json:"code,omitempty"`
	Message          string                `json:"message,omitempty"`
	Models           []dshModelFrame       `json:"models,omitempty"`
	Questions        []dshQuestion         `json:"questions,omitempty"`
	Capabilities     *dshCapabilitiesFrame `json:"capabilities,omitempty"`
	State            string                `json:"state,omitempty"`
	Command          string                `json:"command,omitempty"`
	Reason           string                `json:"reason,omitempty"`
	// Additive `progress` frame (U0): harness-native background work
	// (subagents and DSH job-registry jobs) while the root turn is idle.
	// Older daemons ignore the unknown frame type; newer ones stamp liveness
	// from it without adding a transcript row.
	Source string `json:"source,omitempty"`
	Phase  string `json:"phase,omitempty"`
	JobID  string `json:"id,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Label  string `json:"label,omitempty"`
	Detail string `json:"detail,omitempty"`
	Active *int   `json:"active,omitempty"`
}

type dshThinkingFrame struct {
	SupportedLevels []ThinkingLevel `json:"supported_levels"`
	DefaultLevel    string          `json:"default_level,omitempty"`
}

type dshModelFrame struct {
	ID       string            `json:"id"`
	Label    string            `json:"label"`
	Provider string            `json:"provider,omitempty"`
	Default  bool              `json:"default,omitempty"`
	Thinking *dshThinkingFrame `json:"thinking,omitempty"`
}

func dshLaunchArgs() []string {
	return []string{"--profile", dshProfile, "--stdio"}
}

func parseDshModelID(value string) (*dshModelSelection, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	providerPart, modelPart, ok := strings.Cut(value, "/")
	if !ok || providerPart == "" || modelPart == "" {
		return nil, fmt.Errorf("dsh model must use the provider/model ID advertised by DSH")
	}
	provider, err := url.PathUnescape(providerPart)
	if err != nil {
		return nil, fmt.Errorf("decode dsh model provider: %w", err)
	}
	if strings.TrimSpace(provider) == "" {
		return nil, errors.New("dsh model provider is empty")
	}
	model, err := url.PathUnescape(modelPart)
	if err != nil {
		return nil, fmt.Errorf("decode dsh model ID: %w", err)
	}
	if strings.TrimSpace(model) == "" {
		return nil, errors.New("dsh model ID is empty")
	}
	return &dshModelSelection{Provider: provider, ID: model}, nil
}

func buildDshMCPServers(raw json.RawMessage, logger interface {
	Warn(string, ...any)
}) ([]dshMCPServer, error) {
	servers, err := buildACPMcpServers(raw, nil)
	if err != nil {
		return nil, err
	}
	out := make([]dshMCPServer, 0, len(servers))
	for _, rawServer := range servers {
		server, ok := rawServer.(map[string]any)
		if !ok {
			continue
		}
		name, _ := server["name"].(string)
		if command, _ := server["command"].(string); command != "" {
			entry := dshMCPServer{Name: name, Transport: "stdio", Command: command, Args: []string{}, Env: map[string]string{}}
			if args, ok := server["args"].([]string); ok {
				entry.Args = args
			}
			if pairs, ok := server["env"].([]map[string]any); ok {
				for _, pair := range pairs {
					key, _ := pair["name"].(string)
					value, _ := pair["value"].(string)
					if key != "" {
						entry.Env[key] = value
					}
				}
			}
			out = append(out, entry)
			continue
		}

		transport, _ := server["type"].(string)
		if transport == "sse" {
			return nil, fmt.Errorf("dsh MCP server %q uses SSE, but the DSH runtime supports stdio and streamable HTTP only", name)
		}
		remoteURL, _ := server["url"].(string)
		if remoteURL == "" {
			if logger != nil {
				logger.Warn("skipping invalid DSH MCP server", "name", name)
			}
			continue
		}
		entry := dshMCPServer{Name: name, Transport: "streamable-http", URL: remoteURL, Headers: map[string]string{}}
		if pairs, ok := server["headers"].([]map[string]any); ok {
			for _, pair := range pairs {
				key, _ := pair["name"].(string)
				value, _ := pair["value"].(string)
				if key != "" {
					entry.Headers[key] = value
				}
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

func (b *dshBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	execPath := b.cfg.ExecutablePath
	if execPath == "" {
		execPath = "dsh"
	}
	if _, err := exec.LookPath(execPath); err != nil {
		return nil, fmt.Errorf("dsh executable not found at %q: %w", execPath, err)
	}
	model, err := parseDshModelID(opts.Model)
	if err != nil {
		return nil, err
	}
	mcpServers, err := buildDshMCPServers(opts.McpConfig, b.cfg.Logger)
	if err != nil {
		return nil, fmt.Errorf("dsh: invalid mcp_config: %w", err)
	}

	runCtx, cancel := runContext(ctx, opts.Timeout)
	args := dshLaunchArgsFor(opts)

	requestID := b.cfg.TaskID
	if requestID == "" {
		requestID = "multica-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	state := dshRunState{usage: make(map[string]TokenUsage), requestID: requestID, supplementGate: make(chan struct{}, 1), readyCh: make(chan struct{})}
	command := dshExecuteCommand{
		Version: DshProtocolVersion, Type: "execute", RequestID: requestID,
		Cwd: opts.Cwd, Prompt: prompt, ResumeSessionID: opts.ResumeSessionID,
		ForkParent: opts.ForkParent, Seed: opts.Seed,
		Model: model, ReasoningEffort: opts.ThinkingLevel, MCPServers: mcpServers,
	}
	// Read by the frame reader to tell the forked child's session frame from
	// the parent's; written once, before the reader goroutine starts.
	state.forkParent = command.ForkParent

	cmd := b.cfg.commandAt(execPath).exec(runCtx, args...)
	hideAgentWindow(cmd)
	cmd.Cancel = func() error { return nil }
	cmd.WaitDelay = 10 * time.Second
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	cmd.Env = buildEnv(b.cfg.Env)
	if b.cfg.TaskID != "" {
		cmd.Env = append(cmd.Env, "DSH_SESSION_OWNER=Multica run "+b.cfg.TaskID)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("dsh stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("dsh stdin pipe: %w", err)
	}
	stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[dsh:stderr] "), agentStderrTailBytes)
	cmd.Stderr = stderrBuf
	if err := startOwnedProcessTree(cmd, b.cfg.Logger); err != nil {
		cancel()
		return nil, fmt.Errorf("start dsh: %w", err)
	}

	var writeMu sync.Mutex
	encoder := json.NewEncoder(stdin)
	writeFrame := func(value any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return encoder.Encode(value)
	}
	// A fork command is deliberately NOT written here: it waits for the
	// ready frame below so a bridge without the capability never sees it.
	if command.ForkParent == "" {
		if err := writeFrame(command); err != nil {
			signalProcessGroup(cmd, syscall.SIGKILL)
			_ = waitOwnedProcessTree(cmd)
			cancel()
			return nil, fmt.Errorf("send dsh execute command: %w", err)
		}
	}
	state.writeAnswer = func(command dshAnswerCommand) error { return writeFrame(command) }
	state.writeCommand = writeFrame

	b.cfg.Logger.Info("dsh started", "pid", cmd.Process.Pid, "cwd", opts.Cwd, "model", opts.Model)
	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)
	procDone := make(chan struct{})

	go func() {
		select {
		case <-procDone:
			return
		case <-runCtx.Done():
		}
		_ = writeFrame(dshCancelCommand{Version: DshProtocolVersion, Type: "cancel", RequestID: requestID})
		timer := time.NewTimer(dshCancelGrace)
		defer timer.Stop()
		select {
		case <-procDone:
			return
		case <-timer.C:
		}
		signalProcessGroup(cmd, syscall.SIGTERM)
		if !waitProcessGroupGone(cmd, dshTerminateGrace) {
			signalProcessGroup(cmd, syscall.SIGKILL)
		}
		_ = stdout.Close()
	}()

	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)
		defer func() { _ = stdin.Close() }()
		started := time.Now()
		scanner := newAgentStreamScanner(stdout)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var frame dshFrame
			if err := json.Unmarshal([]byte(line), &frame); err != nil {
				state.invalidFrames++
				continue
			}
			state.frameCount++
			if frame.Type == "session" && frame.Resumed && state.forkRequested.Load() {
				// S3-B2: the bridge refused the seed and resumed the parent. The
				// result must not claim a fork, or the run row would say "seeded"
				// for a conversation that was never seeded.
				b.cfg.Logger.Info("dsh bridge resumed the candidate session instead of forking it",
					"session_id", frame.SessionID)
			}
			handleDshFrame(frame, requestID, msgCh, &state)
		}
		scanErr := scanner.Err()
		if scanErr != nil {
			_ = stdout.Close()
		}
		exitErr := waitOwnedProcessTree(cmd)
		close(procDone)

		result := state.result
		if result == nil {
			result = dshCrashFallbackResult(&state, opts.Timeout, runCtx.Err(), scanErr, exitErr)
		}
		if result.Error != "" {
			result.Error = withAgentStderr(result.Error, "dsh", stderrBuf.Tail())
		}
		result.DshForkUsed = state.forkUsed.Load()
		result.DurationMs = time.Since(started).Milliseconds()
		b.cfg.Logger.Info("dsh finished", "pid", cmd.Process.Pid, "status", result.Status,
			"duration", time.Since(started).Round(time.Millisecond).String(), "frames", state.frameCount,
			"invalid_frames", state.invalidFrames)
		// Replay per-step telemetry after the scan so the callback never runs
		// on the frame reader. Assistant events first (stream order), then
		// one run-level "result" snapshot when usage exists. Nil-guarded.
		if opts.OnStepTelemetry != nil {
			for _, step := range state.stepTelemetry {
				opts.OnStepTelemetry(step)
			}
			var totalUsage TokenUsage
			var resultModel string
			var resultCtx int64
			for key, u := range state.usage {
				ctx := u.InputTokens + u.CacheReadTokens + u.CacheWriteTokens
				if ctx > resultCtx {
					resultCtx = ctx
					resultModel = key
					totalUsage = u
				}
			}
			if totalUsage != (TokenUsage{}) {
				opts.OnStepTelemetry(StepTelemetry{
					StepIndex:     len(state.stepTelemetry),
					EventKind:     "result",
					Model:         resultModel,
					Usage:         totalUsage,
					ContextTokens: state.lastPromptTokens,
				})
			}
		}
		resCh <- *result
	}()

	// S3-B2 (M-138): the seeded start is capability-gated on the ready frame.
	// Waiting here rather than before the reader started is what lets an old
	// bridge keep working: it answers ready without `fork`, and the command
	// that goes out is the plain resume every pre-S3-B2 run sent.
	if command.ForkParent != "" {
		select {
		case <-state.readyCh:
		case <-time.After(dshForkReadyTimeout):
			b.cfg.Logger.Warn("dsh ready frame did not arrive before the fork gate timed out; resuming instead",
				"session_id", command.ForkParent, "timeout", dshForkReadyTimeout.String())
		case <-runCtx.Done():
		}
		if state.forkAdvertised() {
			// Only the request: forkUsed waits for the child's session frame.
			state.forkRequested.Store(true)
			b.cfg.Logger.Info("dsh forking a seeded session",
				"parent_session", command.ForkParent, "seed_bytes", len(command.Seed))
		} else {
			b.cfg.Logger.Info("dsh bridge does not advertise fork; resuming the candidate session instead",
				"session_id", command.ForkParent)
			dshDegradeForkToResume(&command)
		}
		if err := writeFrame(command); err != nil {
			// The reader goroutine owns Wait from here on; kill the group and
			// let it observe the exit so the process is still reaped.
			signalProcessGroup(cmd, syscall.SIGKILL)
			cancel()
			return nil, fmt.Errorf("send dsh execute command: %w", err)
		}
	}

	return &Session{
		Messages: msgCh,
		Result:   resCh,
		// Ask/plan parity (M-109) + steer/queue (M-135): the daemon's
		// supplement loop delivers the human's reply here. A parked question
		// is answered; otherwise the message is steered (next step) or queued
		// (next turn) per the supplement's mode. SupplementReady is true once
		// the bridge confirmed the agent session.
		Supplement: func(ctx context.Context, instruction string, mode string) (*SupplementResult, error) {
			return dshSupplement(&state, instruction, mode, ctx)
		},
		SupplementReady: state.live.Load,
	}, nil
}

type dshRunState struct {
	ready            bool
	sessionID        string
	protocolError    string
	frameCount       int
	invalidFrames    int
	usage            map[string]TokenUsage
	toolCallsStarted bool
	// M-1100: tool calls started but not yet matched by a tool_result, in
	// start order. On an interrupted turn these are the calls whose
	// outcomes are unknown; the failover reconciliation note names them.
	// Written only by handleDshFrame (scanner goroutine), read at result
	// time on the same goroutine / after the scan ends.
	pendingToolCalls map[string]string
	pendingCallOrder []string
	// S3-B1 (M-137): first/last model-request prompt sizes in frame order
	// (input + cache read + cache write). Set by the usage case in
	// handleDshFrame from the bridge's per-request frames; exposed on the
	// Result for the daemon's summary clock.
	usageSeen         bool
	firstPromptTokens int64
	lastPromptTokens  int64
	// stepTelemetry records one "assistant" event per usage frame in stream
	// order. handleDshFrame only appends; Execute replays to
	// opts.OnStepTelemetry after the scan, so the shared recover path (nil
	// channel) and the live reader never invoke the callback.
	stepTelemetry []StepTelemetry
	result        *Result

	// Ask/plan parity state (M-109). The frame handler (scanner goroutine)
	// writes it; Session.Supplement reads and clears it from the daemon's
	// supplement goroutine, hence the mutex. `live` is set once the bridge
	// reports the agent session and backs SupplementReady.
	mu               sync.Mutex
	requestID        string
	questionsCapable bool
	steerCapable     bool
	queueCapable     bool
	pendingCallID    string
	pendingQuestions []dshQuestion
	writeAnswer      func(dshAnswerCommand) error
	writeCommand     func(any) error
	live             atomic.Bool
	// Per-session handshake serialization gate (capacity 1, lazily created for
	// hand-constructed states). Only one dshSupplement call runs the bridge
	// command/ack handshake at a time while waiting callers stay cancellable.
	supplementGate chan struct{}
	// inbox_state correlation (M-134 amendment). Each in-flight handshake binds
	// its own waiter under mu so handleDshFrame routes matching frames only to
	// the active caller and teardown clears only its own waiter. inboxStateCh
	// is retained for legacy unit tests that inject inbox_state directly.
	inboxWaiter  *dshInboxWaiter
	inboxStateCh chan dshInboxState
	// Queue delivery tracking (M-912 P0). A queue supplement counts as
	// delivered only once the bridge reports `applied`: `accepted` means the
	// bridge holds it for the next turn, and a turn that ends first would
	// drop it silently. The queue waiter parks on the turn end instead, so
	// the supplement fails visibly rather than waiting past the run.
	// turnEnded latches when the terminal result frame arrives. A queue
	// waiter that already saw `accepted` watches turnEndedCh and fails with
	// ErrSupplementTurnEnded instead of waiting past the run. Lazily
	// created: states built by hand in tests have no channel until needed.
	turnEnded   bool
	turnEndedCh chan struct{}

	// M-912 required design: deferred queue supplements in FIFO order.
	queueDeferred []chan error

	// S3-B2 (M-138): the ready frame gates the seeded start. readyCh is closed
	// the first time `ready` arrives so Execute can send a fork command only
	// after the capability is known; forkCapable carries that capability.
	// forkRequested records that the fork command went out; forkUsed is set
	// only once the bridge reports a session other than forkParent, so a fork
	// that fails before any session frame never claims a seed.
	readyCh       chan struct{}
	readyClosed   bool
	forkCapable   bool
	forkParent    string
	forkRequested atomic.Bool
	forkSettled   bool
	forkUsed      atomic.Bool
}

// forkAdvertised reports whether the ready frame advertised execute.fork_parent.
func (s *dshRunState) forkAdvertised() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forkCapable
}

type dshInboxState struct {
	Command string
	State   string
	Reason  string
}

type dshInboxWaiter struct {
	command   string
	startedAt time.Time
	ch        chan dshInboxState
}

func (s *dshRunState) supplementGateChan() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.supplementGate == nil {
		s.supplementGate = make(chan struct{}, 1)
	}
	return s.supplementGate
}

// trackToolCallStart records a started tool call as pending (M-1100). A
// frame without a call id cannot be matched to its result, so it is keyed
// by name — a later result for the same name clears the oldest entry.
func (s *dshRunState) trackToolCallStart(callID, name string) {
	if s.pendingToolCalls == nil {
		s.pendingToolCalls = map[string]string{}
	}
	key := callID
	if key == "" {
		key = name
	}
	if _, dup := s.pendingToolCalls[key]; !dup {
		s.pendingCallOrder = append(s.pendingCallOrder, key)
	}
	s.pendingToolCalls[key] = name
}

// trackToolCallResult clears a pending tool call once its result
// arrives. A result without a call id falls back to the tool name,
// matching trackToolCallStart's keying.
func (s *dshRunState) trackToolCallResult(callID, name string) {
	key := callID
	if key == "" {
		key = name
	}
	if _, ok := s.pendingToolCalls[key]; !ok {
		return
	}
	delete(s.pendingToolCalls, key)
	for i, k := range s.pendingCallOrder {
		if k == key {
			s.pendingCallOrder = append(s.pendingCallOrder[:i], s.pendingCallOrder[i+1:]...)
			break
		}
	}
}

// unfinishedToolCalls returns the still-pending tool calls in start order,
// formatted "name (call_id)" so a reconciliation note can name exactly
// which side effects are in doubt (M-1100).
func (s *dshRunState) unfinishedToolCalls() []string {
	if len(s.pendingCallOrder) == 0 {
		return nil
	}
	out := make([]string, 0, len(s.pendingCallOrder))
	for _, key := range s.pendingCallOrder {
		name := s.pendingToolCalls[key]
		if name == "" {
			name = key
		}
		if key != name {
			out = append(out, name+" ("+key+")")
		} else {
			out = append(out, name)
		}
	}
	return out
}

// dshCrashFallbackResult builds the terminal result for a subprocess that
// died mid-execute without sending a result frame (M-1100). Except for
// timeout/cancel and the pre-turn failures (protocol mismatch, died
// before ready) — which keep their own shapes and no interrupted
// evidence — every exit names the process exit mid-turn, carries the
// session id and the unfinished tool calls, and sets NoToolCallsStarted
// from the observed tool-call frames, so the failure classifies as
// turn_interrupted and can fail over (clean when nothing started,
// reconciled when calls are unfinished) instead of dead-stopping as
// agent_error.unknown.
func dshCrashFallbackResult(state *dshRunState, timeout time.Duration, ctxErr, scanErr, exitErr error) *Result {
	unfinished := state.unfinishedToolCalls()
	result := &Result{Status: "failed", SessionID: state.sessionID, Usage: state.usage,
		NoToolCallsStarted:  !state.toolCallsStarted,
		UnfinishedToolCalls: unfinished,
		FirstPromptTokens:   state.firstPromptTokens, LastPromptTokens: state.lastPromptTokens,
		LastContextTokens: state.lastPromptTokens}
	evidence := dshInterruptedEvidence(state.sessionID, unfinished)
	switch {
	case errors.Is(ctxErr, context.DeadlineExceeded):
		result.Status = "timeout"
		result.Error = fmt.Sprintf("dsh timed out after %s", timeout)
		result.NoToolCallsStarted = false
		result.UnfinishedToolCalls = nil
	case errors.Is(ctxErr, context.Canceled):
		result.Status = "cancelled"
		result.Error = "dsh execution cancelled"
		result.NoToolCallsStarted = false
		result.UnfinishedToolCalls = nil
	case scanErr != nil:
		result.Error = fmt.Sprintf("dsh process exited mid-turn (turn interrupted): read dsh event stream: %v%s", scanErr, evidence)
	case state.protocolError != "":
		// A protocol mismatch is a bridge/version failure, not a
		// mid-turn exit: keep the plain error with no interrupted
		// evidence (M-1100 round 2).
		result.Error = state.protocolError
		result.NoToolCallsStarted = false
		result.UnfinishedToolCalls = nil
	case !state.ready:
		// Died before the protocol became ready — a boot failure, not
		// an interrupted turn.
		result.Error = "dsh exited before the runtime protocol became ready"
		result.NoToolCallsStarted = false
		result.UnfinishedToolCalls = nil
	case exitErr != nil:
		result.Error = fmt.Sprintf("dsh process exited mid-turn (turn interrupted): dsh exited with error: %v%s", exitErr, evidence)
	default:
		result.Error = fmt.Sprintf("dsh process exited mid-turn (turn interrupted): dsh exited without a terminal result%s", evidence)
	}
	return result
}

// dshInterruptedEvidence renders the session/unfinished-call suffix every
// interrupted-turn error carries (M-1100), so the failure surface, the
// classifier witnesses and the failover reconciliation note all name the
// same facts.
func dshInterruptedEvidence(sessionID string, unfinished []string) string {
	var b strings.Builder
	if sessionID != "" {
		fmt.Fprintf(&b, " session_id=%s", sessionID)
	}
	if len(unfinished) > 0 {
		fmt.Fprintf(&b, " unfinished_tool_calls=[%s]", strings.Join(unfinished, ", "))
	}
	return b.String()
}

func handleDshFrame(frame dshFrame, requestID string, ch chan<- Message, state *dshRunState) {
	if frame.Version != DshProtocolVersion {
		state.protocolError = fmt.Sprintf("dsh returned unsupported protocol version %d", frame.Version)
		return
	}
	if frame.RequestID != "" && frame.RequestID != requestID {
		return
	}
	switch frame.Type {
	case "ready":
		state.ready = frame.Runtime == "dsh"
		state.mu.Lock()
		if frame.Capabilities != nil {
			state.questionsCapable = frame.Capabilities.Questions
			state.steerCapable = frame.Capabilities.Steer
			state.queueCapable = frame.Capabilities.Queue
			state.forkCapable = frame.Capabilities.Fork
		} else {
			state.questionsCapable = false
			state.steerCapable = false
			state.queueCapable = false
			state.forkCapable = false
		}
		if state.readyCh != nil && !state.readyClosed {
			state.readyClosed = true
			close(state.readyCh)
		}
		state.mu.Unlock()
	case "inbox_state":
		// M-912 required design: resolve deferred queue supplements in FIFO
		// order. applied -> oldest succeeds; rejected -> oldest fails.
		if frame.Command == "queue" && (frame.State == "applied" || frame.State == "rejected") {
			state.mu.Lock()
			if len(state.queueDeferred) > 0 {
				done := state.queueDeferred[0]
				state.queueDeferred = state.queueDeferred[1:]
				state.mu.Unlock()
				var resErr error
				if frame.State == "rejected" {
					resErr = dshDeferredQueueError(frame)
				}
				select {
				case done <- resErr:
				default:
				}
			} else {
				state.mu.Unlock()
			}
		}
		state.mu.Lock()
		waiter := state.inboxWaiter
		state.mu.Unlock()
		if waiter != nil && frame.Command == waiter.command && !time.Now().Before(waiter.startedAt) {
			select {
			case waiter.ch <- dshInboxState{Command: frame.Command, State: frame.State, Reason: frame.Reason}:
			default:
			}
		}
	case "session":
		state.sessionID = frame.SessionID
		state.live.Store(true)
		// S3-B2: the first session frame after a fork request settles it. A
		// new id that is not the parent's is the forked child; `resumed: true`
		// or the parent's own id means the bridge refused the seed and resumed
		// the parent, so the run row says "resumed warm", never "seeded".
		if state.forkRequested.Load() && !state.forkSettled {
			state.forkSettled = true
			state.forkUsed.Store(!frame.Resumed && frame.SessionID != "" && frame.SessionID != state.forkParent)
		}
		trySend(ch, Message{Type: MessageStatus, Status: "running", SessionID: frame.SessionID})
	case "progress":
		// Harness-native background work while the root turn is idle (U0).
		// A bare status frame resets the daemon's idle clock (any message on
		// the stream does) without counting as first output or writing a
		// transcript row, so a run waiting on DSH jobs/subagents is never
		// mistaken for a hung one.
		trySend(ch, Message{Type: MessageStatus, Status: "progress", Content: dshProgressText(frame)})
	case "text":
		if frame.Content != "" {
			trySend(ch, Message{Type: MessageText, Content: frame.Content})
		}
	case "thinking":
		if frame.Content != "" {
			trySend(ch, Message{Type: MessageThinking, Content: frame.Content})
		}
	case "tool_call":
		state.toolCallsStarted = true
		state.trackToolCallStart(frame.CallID, frame.Name)
		input := map[string]any{}
		if frame.Arguments != "" && json.Unmarshal([]byte(frame.Arguments), &input) != nil {
			input = map[string]any{"raw": frame.Arguments}
		}
		trySend(ch, Message{Type: MessageToolUse, Tool: frame.Name, CallID: frame.CallID, Input: input})
	case "tool_result":
		state.trackToolCallResult(frame.CallID, frame.Name)
		trySend(ch, Message{Type: MessageToolResult, Tool: frame.Name, CallID: frame.CallID, Output: frame.Output})
	case "question":
		// Ask/plan parity (M-109): the bridge parked the run on a user
		// question (ask_user_question, or exit_plan_mode's plan review).
		// Record it so Supplement can correlate the human's answer, and
		// surface the rendered questions on the transcript.
		if len(frame.Questions) == 0 {
			break
		}
		callID := frame.CallID
		if callID == "" {
			callID = "question-" + strconv.Itoa(state.frameCount)
		}
		state.mu.Lock()
		state.pendingCallID = callID
		state.pendingQuestions = append([]dshQuestion(nil), frame.Questions...)
		state.mu.Unlock()
		trySend(ch, Message{
			Type:    MessageQuestion,
			CallID:  callID,
			Content: renderDshQuestions(frame.Questions),
			Input:   dshQuestionInput(frame.Questions),
		})
	case "usage":
		key := frame.Model
		if frame.Provider != "" {
			key = frame.Provider + "/" + frame.Model
		}
		model := frame.Model
		if model == "" {
			model = "unknown"
		}
		stepUsage := TokenUsage{
			InputTokens:      frame.InputTokens,
			OutputTokens:     frame.OutputTokens,
			CacheReadTokens:  frame.CacheReadTokens,
			CacheWriteTokens: frame.CacheWriteTokens,
		}
		if key != "" {
			usage := state.usage[key]
			usage.InputTokens += frame.InputTokens
			usage.OutputTokens += frame.OutputTokens
			usage.CacheReadTokens += frame.CacheReadTokens
			usage.CacheWriteTokens += frame.CacheWriteTokens
			state.usage[key] = usage
		}
		// One "assistant" event per usage frame (one model request). A
		// zero-total frame is protocol noise and records nothing.
		if stepUsage != (TokenUsage{}) {
			state.stepTelemetry = append(state.stepTelemetry, StepTelemetry{
				StepIndex:     len(state.stepTelemetry),
				EventKind:     "assistant",
				Model:         model,
				Usage:         stepUsage,
				ContextTokens: stepUsage.InputTokens + stepUsage.CacheReadTokens + stepUsage.CacheWriteTokens,
			})
		}
		// S3-B1 (M-137): the bridge emits one usage frame per model request
		// (per assistant message), so frame order gives the run's first and
		// last request prompt sizes. The usage map above accumulates billed
		// volume per model — the wrong measure for the summary clock's
		// trigger, which is conversation growth, not billed tokens.
		promptTokens := frame.InputTokens + frame.CacheReadTokens + frame.CacheWriteTokens
		if !state.usageSeen {
			state.usageSeen = true
			state.firstPromptTokens = promptTokens
		}
		state.lastPromptTokens = promptTokens
	case "protocol_error":
		state.protocolError = strings.TrimSpace(frame.Code + ": " + frame.Message)
	case "result":
		state.mu.Lock()
		for _, done := range state.queueDeferred {
			select {
			case done <- fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded):
			default:
			}
		}
		state.queueDeferred = nil
		state.mu.Unlock()
		markDshTurnEnded(state)
		interrupted := strings.EqualFold(frame.Status, "interrupted") || strings.EqualFold(frame.StopReason, "interrupted") ||
			strings.EqualFold(frame.Reason, "interrupted") || (frame.Error != nil && strings.EqualFold(frame.Error.Code, "INTERRUPTED"))
		errorText := ""
		if frame.Error != nil {
			errorText = strings.TrimSpace(frame.Error.Code + ": " + frame.Error.Message)
		}
		unfinished := state.unfinishedToolCalls()
		sessionID := frame.SessionID
		if sessionID == "" {
			sessionID = state.sessionID
		}
		if interrupted {
			// M-1100: name the cause explicitly even when the bridge
			// supplied its own error (live @multica-ai/dsh-runtime sends
			// code DSH_TURN_FAILED, message "DSH turn ended with
			// interrupted", stop_reason interrupted — with no session id).
			// The classifier's turn-interrupted witnesses match the
			// prefix; the evidence suffix names the session and the
			// unfinished tool calls whose outcomes are unknown.
			text := "dsh process exited mid-turn (turn interrupted)"
			if errorText != "" {
				text += ": " + errorText
			}
			errorText = text + dshInterruptedEvidence(sessionID, unfinished)
		}
		// M-1089 5b: recognize DSH_RESUME_REJECTED error code; transient when
		// the session is "already owned by" another provider.
		resumeRejected := frame.ResumeRejected
		resumeRejectedTransient := false
		if frame.Error != nil && strings.EqualFold(frame.Error.Code, "DSH_RESUME_REJECTED") {
			resumeRejected = true
		}
		if resumeRejected && frame.Error != nil && strings.Contains(strings.ToLower(frame.Error.Message), "already owned by") {
			resumeRejected = false
			resumeRejectedTransient = true
		}
		resultStatus := frame.Status
		if interrupted {
			resultStatus = "failed"
		}
		state.result = &Result{
			Status: resultStatus, Output: frame.Output, Error: errorText,
			SessionID: frame.SessionID, Usage: state.usage, ResumeRejected: resumeRejected,
			ResumeRejectedTransient: resumeRejectedTransient,
			NoToolCallsStarted:      interrupted && !state.toolCallsStarted,
			UnfinishedToolCalls:     unfinished,
			FirstPromptTokens:       state.firstPromptTokens, LastPromptTokens: state.lastPromptTokens,
			LastContextTokens: state.lastPromptTokens,
		}
		if state.result.SessionID == "" {
			state.result.SessionID = state.sessionID
		}
	}
}

// removeDshDeferred unregisters a pre-registered deferred queue slot. It is
// used for the local failure paths (command writer gone, send error, ctx end,
// ack timeout) so a stale slot cannot later be resolved by an unrelated frame.
// The caller must hold state.mu.
func removeDshDeferred(state *dshRunState, done chan error) {
	for i, d := range state.queueDeferred {
		if d == done {
			state.queueDeferred = append(state.queueDeferred[:i], state.queueDeferred[i+1:]...)
			return
		}
	}
}

// dshDeferredQueueError is the resolution error for a rejected queued
// supplement. Rejected means the turn could not take it, which the daemon
// settles as turn_ended so the retry route offers a resend.
func dshDeferredQueueError(frame dshFrame) error {
	reason := strings.TrimSpace(frame.Reason)
	base := ErrSupplementTurnEnded
	if reason != "" {
		base = fmt.Errorf("%s: %w", reason, ErrSupplementTurnEnded)
	}
	return fmt.Errorf("turn ended before the queued message was applied: %w", base)
}

// markDshTurnEnded latches the terminal result so a queue waiter that already
// saw `accepted` stops waiting for an `applied` that can never arrive. Safe
// for hand-built states: the channel is only created when a waiter needs it,
// while the flag alone is enough for a waiter that starts after the result.
func markDshTurnEnded(state *dshRunState) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.turnEnded {
		return
	}
	state.turnEnded = true
	if state.turnEndedCh != nil {
		close(state.turnEndedCh)
	}
}

// dshTurnEndedChan returns the channel closed when the terminal result frame
// arrives, creating it on first use under the state lock.
func dshTurnEndedChan(state *dshRunState) <-chan struct{} {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.turnEndedCh == nil {
		state.turnEndedCh = make(chan struct{})
		if state.turnEnded {
			close(state.turnEndedCh)
		}
	}
	return state.turnEndedCh
}

// dshTurnEnded reports whether the terminal result frame has arrived.
func dshTurnEnded(state *dshRunState) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.turnEnded
}

// dshProgressText renders one `progress` frame as a compact diagnostic string
// for logs and tests. It is never persisted to the transcript.
func dshProgressText(frame dshFrame) string {
	parts := []string{frame.Source, frame.Phase}
	if frame.JobID != "" {
		parts = append(parts, frame.JobID)
	}
	if frame.Label != "" {
		parts = append(parts, frame.Label)
	}
	if frame.Status != "" {
		parts = append(parts, frame.Status)
	}
	if frame.Active != nil {
		parts = append(parts, strconv.Itoa(*frame.Active))
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// dshQuestionInput is the structured half of a question row: the same list the
// bridge sent, in a shape a client can build a form from.
//
// The row carries both halves and needs them both. `content` stays the human
// rendering, so a client that does not know this payload — or a mirror that
// stores nothing but text — still shows the member the question and its
// options. `input.questions` is what lets the fork's Inbox render the ask as
// the card the member answers in place instead of retyping a reply. Lives
// under the same `input` key tool calls use, so the transcript row needs no new
// column.
//
// Keys are snake_case (multi_select) to match the server-side JSON conventions
// the client parses; the bridge's camelCase is flattened here, at the one
// boundary that owns the translation.
func dshQuestionInput(questions []dshQuestion) map[string]any {
	list := make([]any, 0, len(questions))
	for _, question := range questions {
		options := make([]any, 0, len(question.Options))
		for _, option := range question.Options {
			entry := map[string]any{"label": option.Label}
			if option.Description != "" {
				entry["description"] = option.Description
			}
			options = append(options, entry)
		}
		item := map[string]any{
			"id":       question.ID,
			"question": question.Question,
			"options":  options,
		}
		if question.Header != "" {
			item["header"] = question.Header
		}
		if question.Detail != "" {
			item["detail"] = question.Detail
		}
		if question.MultiSelect {
			item["multi_select"] = true
		}
		if question.Intent != nil {
			intent := map[string]any{"kind": question.Intent.Kind}
			if question.Intent.Approve != "" {
				intent["approve"] = question.Intent.Approve
			}
			item["intent"] = intent
		}
		list = append(list, item)
	}
	return map[string]any{"questions": list}
}

// renderDshQuestions renders parked questions for the transcript line the
// daemon posts — the member answers by commenting on the issue addressed to
// the agent, and the daemon steers that reply back through Supplement.
func renderDshQuestions(questions []dshQuestion) string {
	var b strings.Builder
	b.WriteString("❓ The agent needs your answer — reply to this issue mentioning the agent.\n")
	for i, question := range questions {
		fmt.Fprintf(&b, "\n**Q%d**", i+1)
		if header := strings.TrimSpace(question.Header); header != "" {
			fmt.Fprintf(&b, " (%s)", header)
		}
		fmt.Fprintf(&b, ": %s\n", strings.TrimSpace(question.Question))
		if detail := strings.TrimSpace(question.Detail); detail != "" {
			b.WriteString(detail)
			b.WriteByte('\n')
		}
		for _, option := range question.Options {
			if description := strings.TrimSpace(option.Description); description != "" {
				fmt.Fprintf(&b, "- %s — %s\n", option.Label, description)
			} else {
				fmt.Fprintf(&b, "- %s\n", option.Label)
			}
		}
		if intent := question.Intent; intent != nil && intent.Kind == "plan-review" && intent.Approve != "" {
			fmt.Fprintf(&b, "📋 Plan review — reply *%s* to approve the plan above, or reply with your feedback to keep planning.\n", intent.Approve)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// dshSupplementMessageMarkers precede the author's own words in the framed
// instruction formatTaskSupplementInstruction builds: one per author kind. The
// framing exists for ordinary steering; an answer must carry the author's
// words, not the frame.
var dshSupplementMessageMarkers = []string{"Human message:\n", "Agent message:\n"}

func dshSupplementContent(instruction string) string {
	// The frame's own marker comes first; a marker inside the author's words must not win.
	cut, markerLen := -1, 0
	for _, marker := range dshSupplementMessageMarkers {
		if i := strings.Index(instruction, marker); i >= 0 && (cut < 0 || i < cut) {
			cut, markerLen = i, len(marker)
		}
	}
	if cut < 0 {
		return strings.TrimSpace(instruction)
	}
	return strings.TrimSpace(instruction[cut+markerLen:])
}

// dshSupplement delivers a human message to the bridge as an answer (when a
// question is parked), a steer (next step) or a queue (next turn), per mode.
// A steer returns once the bridge accepts it. A queue returns only once the
// bridge applies it; an accepted queue that loses its turn fails with
// ErrSupplementTurnEnded so the daemon settles it as failed (turn_ended)
// instead of dropping it silently.
func acquireDshSupplementGate(ctx context.Context, state *dshRunState, mode string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var ended <-chan struct{}
	if mode == "queue" {
		if dshTurnEnded(state) {
			return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
		}
		ended = dshTurnEndedChan(state)
	}
	gate := state.supplementGateChan()
	select {
	case gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate
			return nil, err
		}
		if mode == "queue" && dshTurnEnded(state) {
			<-gate
			return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
		}
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-ended:
		return nil, fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
	}
}

func dshSupplement(state *dshRunState, instruction, mode string, ctx context.Context) (*SupplementResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if mode == "" {
		mode = "steer"
	}
	releaseGate, err := acquireDshSupplementGate(ctx, state, mode)
	if err != nil {
		if mode == "queue" && errors.Is(err, ErrSupplementTurnEnded) {
			done := make(chan error, 1)
			done <- err
			close(done)
			return &SupplementResult{Done: done}, nil
		}
		return nil, err
	}
	defer releaseGate()

	state.mu.Lock()
	if state.pendingCallID != "" {
		state.mu.Unlock()
		if mode == SupplementModeNotice {
			return nil, errors.New("dsh run is waiting on a question")
		}
		err := answerDshQuestion(state, instruction)
		done := make(chan error, 1)
		done <- err
		close(done)
		return &SupplementResult{Done: done}, err
	}
	var capable bool
	if mode == "queue" {
		capable = state.queueCapable
	} else {
		mode = "steer"
		capable = state.steerCapable
	}
	if !capable {
		questionsCapable := state.questionsCapable
		state.mu.Unlock()
		return nil, dshSupplementUnsupported(mode, questionsCapable)
	}
	writeCommand := state.writeCommand
	if writeCommand == nil {
		state.mu.Unlock()
		return nil, errors.New("dsh command writer is unavailable")
	}
	requestID := state.requestID
	legacyCh := state.inboxStateCh
	for len(legacyCh) > 0 {
		<-legacyCh
	}
	waiter := &dshInboxWaiter{
		command:   mode,
		startedAt: time.Now(),
		ch:        make(chan dshInboxState, 16),
	}
	state.inboxWaiter = waiter
	// Pre-register a deferred slot for queue supplements so a frame that is
	// scanned before this call registers (applied/rejected/result) still
	// resolves the same done channel.
	var queuedDone chan error
	if mode == "queue" {
		queuedDone = make(chan error, 1)
		state.queueDeferred = append(state.queueDeferred, queuedDone)
	}
	state.mu.Unlock()

	defer func() {
		state.mu.Lock()
		if state.inboxWaiter == waiter {
			state.inboxWaiter = nil
		}
		state.mu.Unlock()
	}()

	content := dshSupplementContent(instruction)
	var cmd any
	if mode == "queue" {
		cmd = dshQueueCommand{Version: DshProtocolVersion, Type: "queue", RequestID: requestID, Message: content}
	} else {
		cmd = dshSteerCommand{Version: DshProtocolVersion, Type: "steer", RequestID: requestID, Message: content}
	}
	if err := writeCommand(cmd); err != nil {
		if mode == "queue" && queuedDone != nil {
			state.mu.Lock()
			removeDshDeferred(state, queuedDone)
			state.mu.Unlock()
			select {
			case queuedDone <- err:
			default:
			}
		}
		return nil, err
	}

	if mode != "queue" {
		err := waitForDshInboxState(waiter, legacyCh, mode, ctx)
		done := make(chan error, 1)
		done <- err
		close(done)
		return &SupplementResult{Done: done}, err
	}

	// queue: wait for accepted (or applied/rejected) with timeout, then release
	// the handshake gate so subsequent steer/notice calls can proceed before
	// the queued turn finishes.
	timer := time.NewTimer(dshInboxAckTimeout)
	defer timer.Stop()
	ended := dshTurnEndedChan(state)
	for {
		var is dshInboxState
		select {
		case <-ctx.Done():
			state.mu.Lock()
			removeDshDeferred(state, queuedDone)
			state.mu.Unlock()
			if queuedDone != nil {
				select {
				case queuedDone <- ctx.Err():
				default:
				}
				return &SupplementResult{Done: queuedDone}, ctx.Err()
			}
			return nil, ctx.Err()
		case <-ended:
			state.mu.Lock()
			removeDshDeferred(state, queuedDone)
			state.mu.Unlock()
			if queuedDone != nil {
				select {
				case queuedDone <- fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded):
				default:
				}
				return &SupplementResult{Done: queuedDone}, nil
			}
			done := make(chan error, 1)
			done <- fmt.Errorf("turn ended before the queued message was applied: %w", ErrSupplementTurnEnded)
			close(done)
			return &SupplementResult{Done: done}, nil
		case is = <-waiter.ch:
		case is = <-legacyCh:
		case <-timer.C:
			state.mu.Lock()
			removeDshDeferred(state, queuedDone)
			state.mu.Unlock()
			if queuedDone != nil {
				select {
				case queuedDone <- ErrDshInboxUnconfirmed:
				default:
				}
				return &SupplementResult{Done: queuedDone}, ErrDshInboxUnconfirmed
			}
			return nil, ErrDshInboxUnconfirmed
		}
		if is.Command != "" && is.Command != "queue" {
			continue
		}
		switch is.State {
		case "accepted", "applied", "rejected":
			// handleDshFrame is the only resolver of deferred queue slots:
			// `applied` succeeds the oldest, `rejected` fails the oldest as
			// turn-ended, and `result` fails every remaining slot. This
			// first-ack waiter must not resolve locally — with several
			// queues pending, a rejection read here belongs to an older
			// command and would fail this newest slot instead.
			return &SupplementResult{Done: queuedDone}, nil
		default:
			continue
		}
	}
}

// dshSupplementUnsupported names the capability the bridge is missing for a
// steer/queue that found no parked question to answer instead.
func dshSupplementUnsupported(mode string, questionsCapable bool) error {
	if !questionsCapable {
		return fmt.Errorf("dsh runtime bridge cannot take a %s: its ready frame advertises neither `%s` nor `questions`", mode, mode)
	}
	return fmt.Errorf("dsh runtime bridge cannot take a %s: its ready frame does not advertise `%s` (a parked question would have been answered instead, but no question is pending)", mode, mode)
}

// waitForDshInboxState waits for the bridge's answer to one steer. `accepted`
// (or `applied`, if it arrives first) means the bridge took it: delivered.
// `rejected` is a failure carrying the bridge's reason. No answer within
// dshInboxAckTimeout is ErrDshInboxUnconfirmed, never a silent success.
// Queues do not use this wait: their deferred slots are resolved by
// handleDshFrame (and the local ctx/send-failure paths) instead.
func waitForDshInboxState(waiter *dshInboxWaiter, legacyCh <-chan dshInboxState, command string, ctx context.Context) error {
	if waiter == nil || waiter.ch == nil {
		return ErrDshInboxUnconfirmed
	}
	timer := time.NewTimer(dshInboxAckTimeout)
	defer timer.Stop()
	for {
		var is dshInboxState
		select {
		case <-ctx.Done():
			return ctx.Err()
		case is = <-waiter.ch:
		case is = <-legacyCh:
		case <-timer.C:
			return ErrDshInboxUnconfirmed
		}
		if is.Command != "" && is.Command != command {
			continue
		}
		switch is.State {
		case "accepted":
			return nil
		case "applied":
			return nil
		case "rejected":
			if strings.TrimSpace(is.Reason) != "" {
				return errors.New(strings.TrimSpace(is.Reason))
			}
			return errors.New("dsh rejected the supplement")
		default:
			// A state this daemon does not know confirms nothing; keep
			// waiting for one it does, up to the same deadline.
			continue
		}
	}
}

// answerDshQuestion turns one steered human comment into the `answer` command
// that resolves the bridge's parked ask. Free text answers every question as
// custom text — the one deliberate mapping is a plan review answered with
// exactly its approve label, which dsh treats as the approval selection.
func answerDshQuestion(state *dshRunState, instruction string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.questionsCapable {
		return errors.New("dsh runtime bridge predates question answers (no `questions` capability in its ready frame)")
	}
	if state.pendingCallID == "" {
		return errors.New("no question is pending on this dsh run")
	}
	if state.writeAnswer == nil {
		return errors.New("dsh answer writer is unavailable")
	}
	content := dshSupplementContent(instruction)
	answers := make([]dshAnswerItem, 0, len(state.pendingQuestions))
	for _, question := range state.pendingQuestions {
		item := dshAnswerItem{ID: question.ID, Selected: []string{}, Custom: content}
		if intent := question.Intent; intent != nil && intent.Kind == "plan-review" && intent.Approve != "" &&
			strings.EqualFold(content, intent.Approve) {
			item = dshAnswerItem{ID: question.ID, Selected: []string{intent.Approve}}
		}
		answers = append(answers, item)
	}
	err := state.writeAnswer(dshAnswerCommand{
		Version: DshProtocolVersion, Type: "answer", RequestID: state.requestID,
		CallID: state.pendingCallID, Answers: answers,
	})
	if err != nil {
		return fmt.Errorf("send dsh answer command: %w", err)
	}
	state.pendingCallID = ""
	state.pendingQuestions = nil
	return nil
}

// DshSessionSummary is one bridge-produced session summary (S3-B1): dsh's own
// compaction seam reduced the session's useful idle history to Summary,
// estimated at Tokens tokens by the bridge.
type DshSessionSummary struct {
	SessionID string
	Summary   string
	Tokens    int64
	Model     string
}

// ErrDshSummarizeUnsupported reports that the bridge predates the summarize
// command — its ready frame carried no `summarize` capability. The cache clock
// treats this as a skip decision, never as a failure of the session's own run.
var ErrDshSummarizeUnsupported = errors.New("dsh runtime bridge predates the summarize command (no `summarize` capability in its ready frame)")

// ErrDshSummaryOverCap reports that the bridge refused to return a summary
// above the requested token budget (error code DSH_SUMMARY_OVER_CAP).
var ErrDshSummaryOverCap = errors.New("dsh summary exceeds the requested token budget")

const dshSummaryOverCapCode = "DSH_SUMMARY_OVER_CAP"

// dshSummarizeTimeout bounds the whole summarize process: a fresh dsh boots,
// resumes the idle session, and makes one model-backed compaction call. It is
// a ceiling, not an expectation — a summary of a ~20K-token conversation is a
// single short completion.
const dshSummarizeTimeout = 15 * time.Minute

// SummarizeSession resumes sessionID in a fresh bridge process and asks dsh's
// own compaction seam for a summary of its idle history (S3-B1). The process
// exists only while this call runs: the daemon's cache clock never keeps an
// idle dsh alive, and this is the one bridge invocation it makes when it
// fires. The bridge must have advertised the `summarize` capability on its
// ready frame; anything older fails with ErrDshSummarizeUnsupported before any
// command is written.
//
// cwd is the directory the bridge process runs in: the bridge keys sessions by
// cwd, so a summarize from another directory would not find the session. The
// bridge also needs the backend's env (e.g. MULTICA_DSH_SESSION_ROOT) to find
// the session store. A positive maxTokens is forwarded only to a bridge that
// advertised `summarize_max_tokens`; an older bridge gets the command without
// it and the caller must enforce the budget on the returned summary.
func (b *dshBackend) SummarizeSession(ctx context.Context, sessionID, model, cwd string, maxTokens int64) (*DshSessionSummary, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("dsh summarize: session id is empty")
	}
	execPath := b.cfg.ExecutablePath
	if execPath == "" {
		execPath = "dsh"
	}
	if _, err := exec.LookPath(execPath); err != nil {
		return nil, fmt.Errorf("dsh executable not found at %q: %w", execPath, err)
	}
	selection, err := parseDshModelID(model)
	if err != nil {
		return nil, err
	}

	runCtx, cancel := runContext(ctx, dshSummarizeTimeout)
	defer cancel()
	cmd := b.cfg.commandAt(execPath).exec(runCtx, dshLaunchArgs()...)
	hideAgentWindow(cmd)
	cmd.Cancel = func() error { return nil }
	cmd.WaitDelay = 10 * time.Second
	if cwd != "" {
		cmd.Dir = cwd
	}
	cmd.Env = buildEnv(b.cfg.Env)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("dsh stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("dsh stdin pipe: %w", err)
	}
	stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[dsh:stderr] "), agentStderrTailBytes)
	cmd.Stderr = stderrBuf
	if err := startOwnedProcessTree(cmd, b.cfg.Logger); err != nil {
		return nil, fmt.Errorf("start dsh: %w", err)
	}

	requestID := b.cfg.TaskID
	if requestID == "" {
		requestID = "multica-summarize-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	var writeMu sync.Mutex
	encoder := json.NewEncoder(stdin)
	writeFrame := func(value any) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return encoder.Encode(value)
	}

	procDone := make(chan struct{})
	go func() {
		select {
		case <-procDone:
			return
		case <-runCtx.Done():
		}
		_ = writeFrame(dshCancelCommand{Version: DshProtocolVersion, Type: "cancel", RequestID: requestID})
		timer := time.NewTimer(dshCancelGrace)
		defer timer.Stop()
		select {
		case <-procDone:
			return
		case <-timer.C:
		}
		signalProcessGroup(cmd, syscall.SIGTERM)
		if !waitProcessGroupGone(cmd, dshTerminateGrace) {
			signalProcessGroup(cmd, syscall.SIGKILL)
		}
		_ = stdout.Close()
	}()

	var (
		summary      *DshSessionSummary
		reportedID   string
		protocolErr  error
		terminalSeen bool
	)
	command := dshSummarizeCommand{
		Version: DshProtocolVersion, Type: "summarize", RequestID: requestID,
		SessionID: sessionID, Model: selection,
	}
	scanner := newAgentStreamScanner(stdout)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var frame dshFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			continue
		}
		if frame.Version != DshProtocolVersion {
			protocolErr = fmt.Errorf("dsh returned unsupported protocol version %d", frame.Version)
			break
		}
		if frame.RequestID != "" && frame.RequestID != requestID {
			continue
		}
		switch frame.Type {
		case "ready":
			if frame.Capabilities == nil || !frame.Capabilities.Summarize {
				protocolErr = ErrDshSummarizeUnsupported
				signalProcessGroup(cmd, syscall.SIGKILL)
				break
			}
			// The command goes out only after the capability check: a bridge
			// that predates summarize never even sees the request.
			if maxTokens > 0 && frame.Capabilities.SummarizeMaxTokens {
				command.MaxTokens = maxTokens
			}
			if err := writeFrame(command); err != nil {
				protocolErr = fmt.Errorf("send dsh summarize command: %w", err)
			}
		case "session":
			if frame.SessionID != "" {
				reportedID = frame.SessionID
			}
		case "summary":
			summary = &DshSessionSummary{Summary: frame.Summary, Tokens: frame.SummaryTokens, Model: frame.Model}
		case "protocol_error":
			protocolErr = fmt.Errorf("dsh summarize protocol error: %s", strings.TrimSpace(frame.Code+": "+frame.Message))
		case "result":
			terminalSeen = true
			if frame.Status != "completed" {
				message := strings.TrimSpace(frame.Code + ": " + frame.Message)
				if frame.Error != nil {
					message = strings.TrimSpace(frame.Error.Code + ": " + frame.Error.Message)
				}
				if message == "" {
					message = "dsh ended the summarize request without a usable result"
				}
				if frame.Error != nil && frame.Error.Code == dshSummaryOverCapCode {
					protocolErr = fmt.Errorf("dsh summarize failed: %s: %w", message, ErrDshSummaryOverCap)
				} else {
					protocolErr = fmt.Errorf("dsh summarize failed: %s", message)
				}
			}
			if frame.SessionID != "" {
				reportedID = frame.SessionID
			}
		}
		if terminalSeen || protocolErr != nil {
			break
		}
	}
	scanErr := scanner.Err()
	exitErr := waitOwnedProcessTree(cmd)

	if protocolErr != nil {
		if errors.Is(protocolErr, ErrDshSummarizeUnsupported) {
			b.cfg.Logger.Info("dsh summarize skipped: bridge lacks the summarize capability", "session_id", sessionID)
			return nil, ErrDshSummarizeUnsupported
		}
		return nil, protocolErr
	}
	if scanErr != nil {
		return nil, fmt.Errorf("read dsh summarize stream: %w", scanErr)
	}
	if !terminalSeen {
		message := fmt.Sprintf("dsh exited without a summarize result (exit: %v)", exitErr)
		return nil, errors.New(withAgentStderr(message, "dsh", stderrBuf.Tail()))
	}
	if summary == nil {
		return nil, errors.New("dsh summarize completed without a summary frame")
	}
	if reportedID == "" {
		reportedID = sessionID
	}
	if reportedID != sessionID {
		return nil, fmt.Errorf("dsh summarized session %q, expected %q", reportedID, sessionID)
	}
	summary.SessionID = reportedID
	if summary.Model == "" {
		summary.Model = model
	}
	return summary, nil
}

func discoverDshModels(ctx context.Context, runtimeCmd Command) ([]Model, error) {
	if runtimeCmd.Path == "" {
		runtimeCmd.Path = "dsh"
	}
	// M-1154: the discovery probe had no deadline and no process-tree kill, so a
	// wedged binary (hung before the handshake) parked task startup forever —
	// the daemon's 30s liveness watchdog never fired because the task had no
	// session yet. Bound the whole probe and kill the process tree when it
	// expires, so the probe always terminates even if the binary ignores ctx.
	ctx, cancelModels := context.WithTimeout(ctx, dshModelsTimeout)
	defer cancelModels()
	cmd := runtimeCmd.exec(ctx, "--profile", dshProfile, "--list-models")
	hideAgentWindow(cmd)
	cmd.WaitDelay = time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Keep a bounded stderr tail: a discovery failure that only reports "exit
	// status N" is root-cause-unusable, and the tail rides the returned error.
	// The inner writer stays io.Discard because the probe has no logger (a bare
	// Command, and tests build one without), and logWriter would nil-panic.
	stderrTail := newStderrTail(io.Discard, 4096)
	cmd.Stderr = stderrTail
	if err := startOwnedProcessTree(cmd, runtimeCmd.logger); err != nil {
		return nil, err
	}
	// Watchdog: when the deadline fires the scanner below is still blocked on a
	// wedged stdout. Killing the process tree closes the pipe, unblocks the
	// scan, and lets Wait return so the error path can report the tail.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
			signalProcessGroup(cmd, syscall.SIGTERM)
			if !waitProcessGroupGone(cmd, dshTerminateGrace) {
				signalProcessGroup(cmd, syscall.SIGKILL)
			}
		}
	}()
	var models []Model
	scanner := newAgentStreamScanner(stdout)
	for scanner.Scan() {
		var frame dshFrame
		if json.Unmarshal(scanner.Bytes(), &frame) != nil || frame.Version != DshProtocolVersion || frame.Type != "models" {
			continue
		}
		for _, item := range frame.Models {
			model := Model{ID: item.ID, Label: item.Label, Provider: item.Provider, Default: item.Default}
			if item.Thinking != nil && len(item.Thinking.SupportedLevels) > 0 {
				model.Thinking = &ModelThinking{SupportedLevels: item.Thinking.SupportedLevels, DefaultLevel: item.Thinking.DefaultLevel}
			}
			models = append(models, model)
		}
	}
	scanErr := scanner.Err()
	exitErr := waitOwnedProcessTree(cmd)
	// Compose a diagnostic fragment from the captured stderr once, reused below.
	diag := sanitizeAgentDiagnostic(stderrTail.Tail())
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if diag == "" {
			return nil, fmt.Errorf("dsh model discovery exceeded %s", dshModelsTimeout)
		}
		return nil, fmt.Errorf("dsh model discovery exceeded %s; dsh stderr: %s", dshModelsTimeout, diag)
	}
	if scanErr != nil {
		return nil, errors.New(withAgentStderr(scanErr.Error(), "dsh", diag))
	}
	if exitErr != nil {
		return nil, errors.New(withAgentStderr(exitErr.Error(), "dsh", diag))
	}
	if len(models) == 0 {
		return nil, errors.New("dsh returned an empty model catalog")
	}
	return models, nil
}
