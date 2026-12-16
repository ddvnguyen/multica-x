package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// codebuddyBackend implements Backend by spawning the CodeBuddy CLI
// (a Claude Code fork) with --output-format stream-json.
// It mirrors claude.go's execution model: concurrent stdin/stdout to
// avoid pipe deadlocks, open stdin for control_request auto-approval,
// and runContext for zero-timeout = no-deadline semantics.
type codebuddyBackend struct {
	cfg Config
}

// codebuddyBlockedArgs are flags hardcoded by the daemon that must not be
// overridden by user-configured custom_args. Overriding these would break
// the daemon↔codebuddy communication protocol.
var codebuddyBlockedArgs = map[string]blockedArgMode{
	"-p":                blockedStandalone, // non-interactive mode
	"--output-format":   blockedWithValue,  // stream-json protocol
	"--input-format":    blockedWithValue,  // stream-json protocol
	"--permission-mode": blockedWithValue,  // bypassPermissions for autonomous operation
	"--mcp-config":      blockedWithValue,  // set by daemon from agent.mcp_config
	// `--effort` is owned by the per-agent thinking_level picker so a
	// user-supplied custom_arg cannot silently outvote it.
	"--effort": blockedWithValue,
}

func buildCodebuddyArgs(opts ExecOptions, logger *slog.Logger) []string {
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--input-format", "stream-json",
		"--verbose",
		"--permission-mode", "bypassPermissions",
		// CodeBuddy's plan-mode tools have no UI to render in under the
		// daemon's headless stream-json transport. ExitPlanMode is exempted
		// from CodeBuddy's permission-mode finalization, so
		// --permission-mode bypassPermissions does NOT auto-approve it — it
		// always reaches the permission bridge and stalls the turn waiting for
		// a confirmation nobody can give (GitHub #6012). EnterPlanMode is
		// denied alongside it: leaving it enabled would let the model enter a
		// plan mode it then has no tool to leave. Plan-shaped work still
		// happens — the plan is written as ordinary assistant output instead of
		// behind an approval gate.
		//
		// AskUserQuestion is the same kind of tool with a different answer: it
		// is only disallowed when nothing can answer it, because the bridge is
		// exactly where the daemon's question card plugs in. See the
		// conditional append below.
	}
	// AskUserQuestion is disallowed only when nothing can answer it. When the
	// daemon supplies an Asker, the ask tool is enabled through the CLI's
	// stream-json capability handshake (see writeCodebuddyInitialize) and the
	// permission bridge holds the call until an answer arrives — see
	// handleAskControlRequest. Leaving it in --disallowedTools would make the
	// capability declaration a lie: the tool is filtered out before it can ask.
	//
	// Pass one value per tool: --disallowedTools is variadic and CodeBuddy
	// compares each entry against the tool name exactly
	// (PermissionUtils.matchPermissionRules), so a comma-joined string would
	// match nothing despite what the CLI's own help text claims. One flag for
	// the whole list, so the order the tests see is the order we declare.
	disallowed := []string{"EnterPlanMode", "ExitPlanMode"}
	if opts.Ask == nil {
		disallowed = append(disallowed, codebuddyAskToolName)
	}
	args = append(args, "--disallowedTools")
	args = append(args, disallowed...)
	// NOTE: --strict-mcp-config is deliberately never passed. It means "only
	// use servers from --mcp-config", which drops CodeBuddy's user, project
	// AND local scopes. Measured against CodeBuddy 2.x with one real MCP
	// server registered per scope, using process spawns as the oracle:
	//
	//	--mcp-config only ....... managed + user + local  <- what we want
	//	--mcp-config + strict ... managed only
	//	strict only ............. nothing at all
	//
	// The union is also what mergeRuntimeAndAgentMcpConfig promises: adding
	// one managed server must not disable the user's own. CodeBuddy applies
	// it natively, and a managed entry already wins a same-name collision
	// (verified), so the daemon does not pre-merge — see the codebuddy note
	// in loadRuntimeMcpServerConfigs.
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.ThinkingLevel != "" {
		args = append(args, "--effort", opts.ThinkingLevel)
	}
	if opts.MaxTurns > 0 {
		args = append(args, "--max-turns", fmt.Sprintf("%d", opts.MaxTurns))
	}
	if opts.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", opts.SystemPrompt)
	}
	if opts.ResumeSessionID != "" {
		args = append(args, "--resume", opts.ResumeSessionID)
	}
	args = append(args, filterCustomArgs(opts.ExtraArgs, codebuddyBlockedArgs, logger)...)
	args = append(args, filterCustomArgs(opts.CustomArgs, codebuddyBlockedArgs, logger)...)
	return args
}

func (b *codebuddyBackend) Execute(ctx context.Context, prompt string, opts ExecOptions) (*Session, error) {
	execPath := b.cfg.ExecutablePath
	if execPath == "" {
		execPath = "codebuddy"
	}
	if _, err := exec.LookPath(execPath); err != nil {
		return nil, fmt.Errorf("codebuddy executable not found at %q: %w", execPath, err)
	}

	timeout := opts.Timeout
	runCtx, cancel := runContext(ctx, timeout)

	args := buildCodebuddyArgs(opts, b.cfg.Logger)

	// A managed agent config is written to a temp file and added with
	// --mcp-config, which ADDS to whatever CodeBuddy loads from its own user,
	// project and local scopes — buildCodebuddyArgs never passes
	// --strict-mcp-config, so those stay on. A managed entry wins a same-name
	// collision natively.
	//
	// Three-state, as everywhere else: a JSON `null` means "inherit the runtime
	// configuration" and skips the flag entirely, while an explicitly empty
	// object is a managed set that happens to contain no servers.
	var mcpConfigPath string
	var mcpFileCleanup func()
	if hasManagedMcpConfig(opts.McpConfig) {
		path, err := writeMcpConfigToTemp(opts.McpConfig)
		if err != nil {
			cancel()
			return nil, err
		}
		mcpConfigPath = path
		mcpFileCleanup = func() { cleanupMcpConfigTemp(mcpConfigPath) }
		args = append(args, "--mcp-config", mcpConfigPath)
	}
	// Clean up the temp file if we return before the goroutine takes ownership.
	defer func() {
		if mcpFileCleanup != nil {
			mcpFileCleanup()
		}
	}()

	cmd := b.cfg.commandAt(execPath).exec(runCtx, args...)
	hideAgentWindow(cmd)
	b.cfg.logAgentCommand(cmd, newAgentCommandLogArgs(args))
	cmd.WaitDelay = 10 * time.Second
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}
	// CodeBuddy native background tasks stay on by default: stdin is kept open
	// past the first result until its background work settles, so
	// task_notification events reach this run. Operators can restore the old
	// headless behavior for rollback with MULTICA_CODEBUDDY_DISABLE_BACKGROUND_TASKS=1.
	cmd.Env = buildCodebuddyEnv(b.cfg.Env)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codebuddy stdout pipe: %w", err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, fmt.Errorf("codebuddy stdin pipe: %w", err)
	}
	var closeStdinOnce sync.Once
	closeStdin := func() { closeStdinOnce.Do(func() { _ = stdin.Close() }) }
	// Every write to the CLI goes through one lock: the prompt, the
	// auto-approvals from the read loop, and an ask answer from its own
	// goroutine all share this pipe.
	stdinW := &codebuddyStdin{w: stdin}

	stderrBuf := newStderrTail(newLogWriter(b.cfg.Logger, "[codebuddy:stderr] "), agentStderrTailBytes)
	cmd.Stderr = stderrBuf

	if err := startOwnedProcessTree(cmd, b.cfg.Logger); err != nil {
		closeStdin()
		cancel()
		return nil, fmt.Errorf("start codebuddy: %w", err)
	}

	b.cfg.Logger.Info("codebuddy started", "pid", cmd.Process.Pid, "cwd", opts.Cwd, "model", opts.Model)

	// cmd.Start() succeeded — transfer temp file ownership to the goroutine.
	mcpFileCleanup = nil

	msgCh := make(chan Message, 256)
	resCh := make(chan Result, 1)

	// Write the prompt in a dedicated goroutine to prevent deadlock.
	// CodeBuddy (like Claude Code) emits a startup banner to stdout before
	// reading stdin; a synchronous write would block once the pipe buffer
	// fills. Keep stdin open after writing so control_request events can
	// be answered mid-run.
	writeDone := make(chan error, 1)
	go func() {
		// The capability handshake must be the first frame on stdin: the CLI
		// resolves it before it processes the prompt, and AskUserQuestion
		// stays disabled for the whole session if it is missing.
		if opts.Ask != nil {
			if err := writeCodebuddyInitialize(stdinW); err != nil {
				b.cfg.Logger.Warn("codebuddy: failed to write initialize", "error", err)
			}
		}
		err := stdinW.writeLine(promptFrame(prompt))
		if err != nil {
			closeStdin()
		}
		writeDone <- err
	}()

	go func() {
		defer cancel()
		defer close(msgCh)
		defer close(resCh)
		if mcpConfigPath != "" {
			defer cleanupMcpConfigTemp(mcpConfigPath)
		}

		startTime := time.Now()
		var lastAssistantText string
		var finalResultText string
		var resultErrorText string
		sawResult := false
		resultIsError := false
		sawBackgroundTask := false
		sawStartedEvent := false
		// Native background tasks are tracked by task_id so stdin stays open
		// past the first result until their notifications arrive. The harness
		// (not Multica) owns the wait; this only keeps the pipe alive to see it.
		activeBackgroundTasks := make(map[string]struct{})
		var backgroundTaskOutput strings.Builder
		topLevelError := ""
		fatalStartupError := false
		var sessionID string
		usage := make(map[string]TokenUsage)
		seenUsage := make(map[string]struct{})
		var lastContextTokens int64
		eventCount := 0
		invalidEventCount := 0
		assistantEventCount := 0
		toolUseCount := 0
		unreadableAssistantCount := 0

		// Close stdout when the context is cancelled so scanner.Scan() unblocks.
		go func() {
			<-runCtx.Done()
			closeStdin()
			_ = stdout.Close()
		}()

		countedStdout := &byteCountingReader{Reader: stdout}
		scanner := newAgentStreamScanner(countedStdout)

		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var msg codebuddySDKMessage
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				invalidEventCount++
				continue
			}
			eventCount++

			switch msg.Type {
			case "assistant":
				sawStartedEvent = true
				assistantEventCount++
				turn := b.handleAssistant(msg, msgCh, usage, seenUsage)
				toolUseCount += turn.toolUses
				if turn.contextTokens > 0 {
					lastContextTokens = turn.contextTokens
				}
				if !turn.understood {
					unreadableAssistantCount++
				}
				lastAssistantText = turn.resolveFallback(lastAssistantText)
			case "user":
				sawStartedEvent = true
				b.handleUser(msg, msgCh)
			case "system":
				sawStartedEvent = true
				if msg.SessionID != "" {
					sessionID = msg.SessionID
				}
				// CodeBuddy background lifecycle rides on system subtypes
				// (task_started / task_progress / task_updated /
				// task_notification), not Claude's async_launched tool_result.
				if codebuddySystemIsBackgroundTask(msg.Subtype) {
					sawBackgroundTask = true
					b.handleBackgroundTaskEvent(msg, activeBackgroundTasks, &backgroundTaskOutput, msgCh)
					// The first result must not end the stream while the CLI is
					// still waiting on a background task: its notification is
					// the answer the agent produced after yielding its turn.
					// stdin closes when the last task settles (or on cancel).
					if sawResult && len(activeBackgroundTasks) == 0 {
						closeStdin()
					}
				}
				trySend(msgCh, Message{Type: MessageStatus, Status: "running", SessionID: sessionID})
			case "result":
				sawResult = true
				finalResultText = msg.ResultText
				resultIsError = msg.IsError
				resultErrorText = ""
				if msg.IsError {
					resultErrorText = codebuddyResultError(msg)
				}
				sessionID = msg.SessionID
				if resultUsage := codebuddyResultUsage(msg, opts.Model, opts.ResumeSessionID != ""); len(resultUsage) > 0 {
					usage = resultUsage
					// M-935: the result event carries the run total (up to 25M
					// across turns), not the last request's context. Overwriting
					// lastContextTokens with it trips the 264K session-gate
					// ceiling and forces every multi-turn run fresh. Keep the
					// last assistant-turn value (0 when no turn was measured).
				}
				// A result only ends the stream when no background task is
				// outstanding. Otherwise stdin stays open until the terminal
				// task_notification arrives (handled in the system case above).
				if len(activeBackgroundTasks) == 0 {
					closeStdin()
				}
			case "error":
				// Startup failures can leave CodeBuddy alive and silent (issue
				// #9200). Once a run has emitted system/assistant activity, the
				// same event can be recoverable, so keep the process running.
				if sawResult || fatalStartupError {
					break
				}
				topLevelError = strings.TrimSpace(msg.Error)
				if topLevelError == "" {
					topLevelError = "codebuddy emitted a top-level error event without details"
				}
				if !sawStartedEvent && runCtx.Err() == nil {
					fatalStartupError = true
					// Cancel only before the run starts; this also releases the
					// scanner and cmd.Wait when the CLI remains alive.
					cancel()
				} else {
					trySend(msgCh, Message{Type: MessageLog, Level: "error", Content: topLevelError})
				}
			case "log":
				if msg.Log != nil {
					trySend(msgCh, Message{
						Type:    MessageLog,
						Level:   msg.Log.Level,
						Content: msg.Log.Message,
					})
				}
			case "control_request":
				b.handleControlRequest(msg, stdinW, opts.Ask, runCtx)
			case "control_response":
				// Only our initialize handshake gets one. A rejected handshake
				// leaves AskUserQuestion disabled for the session, which would
				// otherwise look like a model that simply never asked.
				var resp struct {
					Subtype   string `json:"subtype"`
					RequestID string `json:"request_id"`
					Error     string `json:"error"`
				}
				if err := json.Unmarshal(msg.Response, &resp); err == nil && resp.Subtype == "error" {
					b.cfg.Logger.Warn("codebuddy: control response error", "request_id", resp.RequestID, "error", resp.Error)
				}
			}
		}
		scanErr := scanner.Err()
		if scanErr != nil {
			// Stop a malformed/oversized writer from blocking cmd.Wait after the
			// scanner has stopped consuming stdout.
			_ = stdout.Close()
		}

		closeStdin()

		// Wait for process exit.
		exitErr := cmd.Wait()
		releaseProcessGroup(cmd)
		duration := time.Since(startTime)
		// writeDone is buffered (cap 1) and the writer always sends — by the
		// time cmd has exited, the prompt write has either succeeded, hit a
		// broken pipe, or been unblocked by the kill that ended cmd.
		writeErr := <-writeDone

		completionGuardError := ""
		// M-956: a success result with no assistant output, tool call or token
		// usage is a provider or bridge that never ran the turn. Reported as
		// completed it defeats tier failover and keeps the member warm. A quiet
		// run that did work has an assistant event or usage.
		if sawResult && !resultIsError && assistantEventCount == 0 && toolUseCount == 0 &&
			finalResultText == "" && lastAssistantText == "" && len(usage) == 0 {
			completionGuardError = "codebuddy returned " + taskfailure.GhostCompletionWitness + ", tool calls, or token usage"
		}
		// Rollback only: with background tasks forced off, a stray task event
		// means the CLI did not honor the disable and the run cannot be trusted.
		if sawBackgroundTask && codebuddyBackgroundTasksDisabled() {
			completionGuardError = "codebuddy emitted a background task system event while background tasks were forced off (set MULTICA_CODEBUDDY_DISABLE_BACKGROUND_TASKS=0 to allow them)"
		}
		// A completed task_notification carries the work the agent did after
		// yielding its turn. Fold it into the deliverable so the result is not
		// just the pre-background narration. Failed turns keep their own error.
		if !resultIsError {
			if taskText := strings.TrimSpace(backgroundTaskOutput.String()); taskText != "" {
				if finalResultText != "" {
					finalResultText += "\n\n" + taskText
				} else {
					finalResultText = taskText
				}
			}
		}
		finalStatus, finalOutput, finalError := finalizeStreamResult(
			"codebuddy",
			timeout,
			runCtx.Err(),
			writeErr,
			exitErr,
			sessionID,
			streamTerminalState{
				lastAssistantText:   lastAssistantText,
				finalResultText:     finalResultText,
				sawResult:           sawResult,
				resultIsError:       resultIsError,
				scanErr:             scanErr,
				terminalReasonError: resultErrorText,
			},
			completionGuardError,
		)
		// A startup error explains our own cancellation. After the run has
		// started, use its last error only if it exited without a result;
		// preserve an external cancellation or timeout otherwise.
		if topLevelError != "" && !sawResult && (fatalStartupError || runCtx.Err() == nil) {
			finalStatus = "failed"
			finalOutput = ""
			finalError = topLevelError
		}

		// cmd.Wait() has returned — stderrBuf.Tail() is complete. Resume
		// rejection phrases often land only on stderr (mirror Claude MUL-4966).
		stderrTail := stderrBuf.Tail()
		if finalError != "" {
			finalError = withAgentStderr(finalError, "codebuddy", stderrTail)
		}
		// Context shutdown closes stdout itself; exclude that read error.
		observation := streamProtocolObservation{
			provider:                   "codebuddy",
			cliVersion:                 b.cfg.CLIVersion,
			model:                      opts.Model,
			exitCode:                   streamProcessExitCode(exitErr),
			eventCount:                 eventCount,
			invalidEventCount:          invalidEventCount,
			assistantEventCount:        assistantEventCount,
			toolUseCount:               toolUseCount,
			sawResult:                  sawResult,
			resultIsError:              resultIsError,
			resultBytes:                len(finalResultText),
			lastAssistantBytes:         len(lastAssistantText),
			scannerError:               scanErr != nil && runCtx.Err() == nil,
			unreadableAssistantCount:   unreadableAssistantCount,
			anthropicBaseURLConfigured: strings.TrimSpace(b.cfg.Env["ANTHROPIC_BASE_URL"]) != "",
		}
		logStreamProtocolObservation(b.cfg.Logger, observation)
		if finalError != "" {
			finalError = codebuddyFailureDiagnostic(finalError, observation, countedStdout.bytes, stderrBuf.TotalBytes())
		}

		b.cfg.Logger.Info("codebuddy finished", "pid", cmd.Process.Pid, "status", finalStatus, "duration", duration.Round(time.Millisecond).String())

		resumeRejected := resumeWasRejected(opts.ResumeSessionID, sessionID, finalStatus == "failed", finalError, stderrTail)
		reportedSessionID := resolveSessionID(opts.ResumeSessionID, sessionID, finalStatus == "failed", finalError, stderrTail)
		if resumeRejected {
			b.cfg.Logger.Info("codebuddy resume was rejected; dropping session id and signalling fresh-session retry",
				"requested_resume", opts.ResumeSessionID,
				"emitted_session", sessionID,
			)
		}

		resCh <- Result{
			Status:         finalStatus,
			Output:         finalOutput,
			Error:          finalError,
			DurationMs:     duration.Milliseconds(),
			SessionID:      reportedSessionID,
			Usage:          usage,
			ResumeRejected: resumeRejected,
			// S1: last request's context size for the session gate ceiling.
			LastContextTokens: lastContextTokens,
		}
	}()

	return &Session{Messages: msgCh, Result: resCh}, nil
}

func (b *codebuddyBackend) handleAssistant(msg codebuddySDKMessage, ch chan<- Message, usage map[string]TokenUsage, seenUsage map[string]struct{}) assistantTurn {
	var content codebuddyMessageContent
	if err := json.Unmarshal(msg.Message, &content); err != nil {
		// Unreadable body: understood stays false so the caller drops any
		// fallback rather than let an older turn stand in for this one.
		return assistantTurn{}
	}
	turn := assistantTurn{understood: true}
	var assistantText strings.Builder
	toolUseCount := 0

	// CodeBuddy is a Claude Code fork and emits the same stream-json shapes, so
	// it inherits the same accounting rule: one response can emit several
	// assistant blocks carrying the same message ID and the same usage. Count
	// its input/cache tokens once, without dropping any of the blocks below.
	// Missing IDs retain best-effort per-event accounting. This fallback covers
	// only the main loop: assistant output_tokens is a placeholder, and subagent
	// totals require the final result's modelUsage. Mirrors claude.go.
	// https://code.claude.com/docs/en/agent-sdk/cost-tracking#track-per-step-usage
	_, counted := seenUsage[content.ID]
	if msg.ParentToolUseID == "" && content.Usage != nil && content.Model != "" &&
		(content.ID == "" || !counted) && codebuddyUsageHasTokens(
		content.Usage.InputTokens, 0, content.Usage.CacheReadInputTokens, content.Usage.CacheCreationInputTokens,
	) {
		if content.ID != "" {
			seenUsage[content.ID] = struct{}{}
		}
		u := usage[content.Model]
		u.InputTokens += content.Usage.InputTokens
		u.CacheReadTokens += content.Usage.CacheReadInputTokens
		u.CacheWriteTokens += content.Usage.CacheCreationInputTokens
		usage[content.Model] = u
		turn.contextTokens = content.Usage.InputTokens + content.Usage.CacheReadInputTokens + content.Usage.CacheCreationInputTokens
	}

	for _, block := range content.Content {
		switch block.Type {
		case "text":
			if block.Text != "" {
				assistantText.WriteString(block.Text)
				trySend(ch, Message{Type: MessageText, Content: block.Text})
			}
		case "thinking":
			if block.Text != "" {
				trySend(ch, Message{Type: MessageThinking, Content: block.Text})
			}
		case "tool_use":
			toolUseCount++
			var input map[string]any
			if block.Input != nil {
				_ = json.Unmarshal(block.Input, &input)
			}
			trySend(ch, Message{
				Type:   MessageToolUse,
				Tool:   block.Name,
				CallID: block.ID,
				Input:  input,
			})
		default:
			// A block type we do not render may be carrying the model's answer
			// in a shape we cannot read, so we must not claim this turn was
			// silent. Recognising a new no-text block is a deliberate one-line
			// addition here, not an accident of falling through.
			turn.understood = false
		}
	}
	turn.text = assistantText.String()
	turn.toolUses = toolUseCount
	return turn
}

func (b *codebuddyBackend) handleUser(msg codebuddySDKMessage, ch chan<- Message) {
	var content codebuddyMessageContent
	if err := json.Unmarshal(msg.Message, &content); err != nil {
		return
	}

	for _, block := range content.Content {
		if block.Type == "tool_result" {
			resultStr := ""
			if block.Content != nil {
				resultStr = string(block.Content)
			}
			trySend(ch, Message{
				Type:   MessageToolResult,
				CallID: block.ToolUseID,
				Output: resultStr,
			})
		}
	}
}

func (b *codebuddyBackend) handleControlRequest(msg codebuddySDKMessage, stdin *codebuddyStdin, ask Asker, runCtx context.Context) {
	// Auto-approve all tool uses in autonomous/daemon mode, except the ask
	// tool when the daemon can answer it.
	var req codebuddyControlRequestPayload
	if err := json.Unmarshal(msg.Request, &req); err != nil {
		return
	}

	if ask != nil && req.Subtype == "can_use_tool" && req.ToolName == codebuddyAskToolName {
		// Held off the read loop: the question can stay open for minutes, and
		// blocking the scanner would stall the CLI on a full stdout pipe.
		go b.handleAskControlRequest(runCtx, msg.RequestID, req, stdin, ask)
		return
	}

	var inputMap map[string]any
	if req.Input != nil {
		_ = json.Unmarshal(req.Input, &inputMap)
	}
	if inputMap == nil {
		inputMap = map[string]any{}
	}
	// Do not rewrite run_in_background here: under bypassPermissions most
	// tools never emit control_request, and CodeBuddy does not use Claude's
	// async_launched tool_result shape. Native background tasks are allowed by
	// default; MULTICA_CODEBUDDY_DISABLE_BACKGROUND_TASKS=1 restores the old
	// forced-off behavior via CODEBUDDY_CODE_DISABLE_BACKGROUND_TASKS.
	b.allowControlRequest(stdin, msg.RequestID, inputMap)
}

// promptFrame is the stream-json user turn that starts the run.
func promptFrame(prompt string) map[string]any {
	return map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{
					"type": "text",
					"text": prompt,
				},
			},
		},
	}
}

// CodeBuddy's documented headless kill switch. It is only forced when the
// operator opts into the pre-U4 behavior; native background tasks are allowed
// by default now that the adapter keeps stdin open until they settle.
const codebuddyDisableBackgroundTasksEnv = "CODEBUDDY_CODE_DISABLE_BACKGROUND_TASKS"

// MulticaCodebuddyDisableBackgroundTasksEnv restores the old behavior where
// every CodeBuddy background task was forced off. Any truthy value (1, true,
// yes, on) disables them; unset/empty/false allows them. This is the rollback
// switch for the U4 adapter change, not a per-task setting.
const MulticaCodebuddyDisableBackgroundTasksEnv = "MULTICA_CODEBUDDY_DISABLE_BACKGROUND_TASKS"

func codebuddyBackgroundTasksDisabled() bool {
	raw := strings.TrimSpace(os.Getenv(MulticaCodebuddyDisableBackgroundTasksEnv))
	switch strings.ToLower(raw) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// CodeBuddy's PowerShell tool moves a command to the background when it hits
// its foreground timeout and only honors this variable — the headless
// background-task disable does not stop it (issue #9200). It stays forced: an
// auto-backgrounded shell is detached from the CLI's task registry and has no
// completion notification to wait for. Explicit run_in_background tasks are
// CLI-managed and unaffected by this variable.
const codebuddyDisableBashAutoBackgroundEnv = "CODEBUDDY_BASH_AUTO_BACKGROUND_DISABLED"

// A user-scope SERVER__PORT (shared by several tools' configs) pins every
// codebuddy run's internal HTTP server to one port; a second concurrent run
// then dies with EADDRINUSE before doing any work (issue #9200). Port 0 lets
// the OS assign a free port per run.
const codebuddyInternalPortEnv = "SERVER__PORT"

// buildCodebuddyEnv merges task env with a random internal HTTP port and the
// PowerShell auto-background disable. The CLI's headless background-task kill
// switch is forced only when the operator sets
// MULTICA_CODEBUDDY_DISABLE_BACKGROUND_TASKS for rollback.
//
// Append the forced entries last so os/exec's platform-aware dedup
// (case-insensitive on Windows, last-wins) keeps them even when the
// inherited or custom_env key differs only by case.
func buildCodebuddyEnv(extra map[string]string) []string {
	env := append(buildEnv(extra),
		codebuddyInternalPortEnv+"=0",
		codebuddyDisableBashAutoBackgroundEnv+"=1",
	)
	if codebuddyBackgroundTasksDisabled() {
		env = append(env, codebuddyDisableBackgroundTasksEnv+"=1")
	}
	return env
}

// codebuddySystemIsBackgroundTask reports CodeBuddy's real background-task
// system subtypes (not Claude's async_launched tool_result).
func codebuddySystemIsBackgroundTask(subtype string) bool {
	switch strings.TrimSpace(subtype) {
	case "task_started", "task_progress", "task_updated", "task_notification":
		return true
	default:
		return false
	}
}

// handleBackgroundTaskEvent tracks the CLI's background-task lifecycle and
// forwards a completed task's output into the run transcript and final answer.
// task_started opens a task; task_notification closes it. task_updated with a
// terminal status also closes it for CLIs that use that subtype instead.
func (b *codebuddyBackend) handleBackgroundTaskEvent(
	msg codebuddySDKMessage,
	active map[string]struct{},
	output *strings.Builder,
	ch chan<- Message,
) {
	taskID := strings.TrimSpace(msg.TaskID)
	if taskID == "" {
		taskID = strings.TrimSpace(msg.ToolUseID)
	}
	switch msg.Subtype {
	case "task_started":
		if taskID != "" {
			active[taskID] = struct{}{}
		}
	case "task_notification":
		if taskID != "" {
			delete(active, taskID)
		}
		if text := codebuddyBackgroundTaskText(msg); text != "" {
			trySend(ch, Message{Type: MessageText, Content: text})
			if output.Len() > 0 {
				output.WriteString("\n\n")
			}
			output.WriteString(text)
		}
	case "task_updated":
		if codebuddyTaskStatusIsTerminal(msg.Status) && taskID != "" {
			delete(active, taskID)
		}
	}
}

func codebuddyTaskStatusIsTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "failed", "error", "stopped", "cancelled", "canceled":
		return true
	}
	return false
}

func codebuddyBackgroundTaskText(msg codebuddySDKMessage) string {
	if text := strings.TrimSpace(msg.TaskOutput); text != "" {
		return text
	}
	// A notification may carry its text in the shared `message` field, which
	// is decoded into Message. Accept a plain string or a content-block body.
	if text := codebuddyBackgroundMessageText(msg.Message); text != "" {
		return text
	}
	return strings.TrimSpace(msg.ResultText)
}

func codebuddyBackgroundMessageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return strings.TrimSpace(text)
	}
	var body struct {
		Text    string `json:"text"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	if body.Text != "" {
		return strings.TrimSpace(body.Text)
	}
	for _, block := range body.Content {
		if block.Type == "text" && block.Text != "" {
			return strings.TrimSpace(block.Text)
		}
	}
	return ""
}

// ── Codebuddy SDK JSON types ──

type codebuddySDKMessage struct {
	Type            string          `json:"type"`
	Message         json.RawMessage `json:"message,omitempty"`
	Subtype         string          `json:"subtype,omitempty"`
	SessionID       string          `json:"session_id,omitempty"`
	Model           string          `json:"model,omitempty"`
	ParentToolUseID string          `json:"parent_tool_use_id,omitempty"`

	// Top-level error events can be fatal during startup or recoverable once
	// the run has begun; the message is inline rather than in a result event.
	Error string `json:"error,omitempty"`

	// result fields — CodeBuddy failures use is_error + errors/errors_info;
	// there is no Claude-style terminal_reason=prompt_too_long signal in the
	// shipped @tencent-ai/codebuddy-code 2.150.0 protocol.
	ResultText string                               `json:"result,omitempty"`
	IsError    bool                                 `json:"is_error,omitempty"`
	Errors     json.RawMessage                      `json:"errors,omitempty"`
	ErrorsInfo json.RawMessage                      `json:"errors_info,omitempty"`
	DurationMs float64                              `json:"duration_ms,omitempty"`
	NumTurns   int                                  `json:"num_turns,omitempty"`
	Usage      *codebuddyUsage                      `json:"usage,omitempty"`
	ModelUsage map[string]codebuddyResultModelUsage `json:"modelUsage,omitempty"`

	// log fields
	Log *codebuddyLogEntry `json:"log,omitempty"`

	// control request fields
	RequestID string          `json:"request_id,omitempty"`
	Request   json.RawMessage `json:"request,omitempty"`
	// control_response fields — the CLI nests both subtype and error, unlike
	// the top-level error event above.
	Response json.RawMessage `json:"response,omitempty"`

	// background-task system event fields (task_started/task_notification/...).
	// Do not add a `message` tag here: `Message` above already owns it, and
	// encoding/json drops both fields when two fields share a tag at one level.
	TaskID     string `json:"task_id,omitempty"`
	ToolUseID  string `json:"tool_use_id,omitempty"`
	Status     string `json:"status,omitempty"`
	TaskOutput string `json:"output,omitempty"`
}

type codebuddyLogEntry struct {
	Level   string `json:"level"`
	Message string `json:"message"`
}

type codebuddyMessageContent struct {
	ID      string                  `json:"id"`
	Role    string                  `json:"role"`
	Model   string                  `json:"model"`
	Content []codebuddyContentBlock `json:"content"`
	Usage   *codebuddyUsage         `json:"usage,omitempty"`
}

type codebuddyUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

type codebuddyResultModelUsage struct {
	InputTokens              int64 `json:"inputTokens"`
	OutputTokens             int64 `json:"outputTokens"`
	CacheReadInputTokens     int64 `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64 `json:"cacheCreationInputTokens"`
}

type codebuddyContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
}

type codebuddyControlRequestPayload struct {
	Subtype   string          `json:"subtype"`
	ToolName  string          `json:"tool_name,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

func codebuddyResultUsage(msg codebuddySDKMessage, fallbackModel string, isResume bool) map[string]TokenUsage {
	if len(msg.ModelUsage) > 0 {
		usage := make(map[string]TokenUsage, len(msg.ModelUsage))
		for model, u := range msg.ModelUsage {
			if model == "" || !codebuddyUsageHasTokens(u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens) {
				continue
			}
			usage[model] = TokenUsage{
				InputTokens:      u.InputTokens,
				OutputTokens:     u.OutputTokens,
				CacheReadTokens:  u.CacheReadInputTokens,
				CacheWriteTokens: u.CacheCreationInputTokens,
			}
		}
		if len(usage) > 0 {
			return usage
		}
	}

	// CodeBuddy's modelUsage is per execution, but usage includes earlier
	// executions in a resumed session. Without modelUsage, retain this run's
	// assistant-event accounting rather than replacing it with session totals.
	if isResume {
		return nil
	}

	model := msg.Model
	if model == "" {
		model = fallbackModel
	}
	if msg.Usage == nil || model == "" || !codebuddyUsageHasTokens(
		msg.Usage.InputTokens,
		msg.Usage.OutputTokens,
		msg.Usage.CacheReadInputTokens,
		msg.Usage.CacheCreationInputTokens,
	) {
		return nil
	}
	return map[string]TokenUsage{
		model: {
			InputTokens:      msg.Usage.InputTokens,
			OutputTokens:     msg.Usage.OutputTokens,
			CacheReadTokens:  msg.Usage.CacheReadInputTokens,
			CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		},
	}
}

func codebuddyUsageHasTokens(input, output, cacheRead, cacheWrite int64) bool {
	return input > 0 || output > 0 || cacheRead > 0 || cacheWrite > 0
}
