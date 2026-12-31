package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestParseDshModelID(t *testing.T) {
	got, err := parseDshModelID("deepseek-official/deepseek-v4%2Fflash")
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != "deepseek-official" || got.ID != "deepseek-v4/flash" {
		t.Fatalf("unexpected model: %#v", got)
	}
	if _, err := parseDshModelID("deepseek-v4-flash"); err == nil {
		t.Fatal("unqualified DSH model should fail")
	}
}

func TestBuildDshMCPServers(t *testing.T) {
	raw := json.RawMessage(`{"mcpServers":{"files":{"command":"node","args":["server.js"],"env":{"TOKEN":"value"}},"remote":{"type":"streamable-http","url":"https://mcp.example/rpc","headers":{"Authorization":"Bearer test"}}}}`)
	got, err := buildDshMCPServers(raw, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d MCP servers", len(got))
	}
	if got[0].Transport != "stdio" || got[0].Command != "node" || got[0].Env["TOKEN"] != "value" {
		t.Fatalf("bad stdio server: %#v", got[0])
	}
	if got[1].Transport != "streamable-http" || got[1].Headers["Authorization"] != "Bearer test" {
		t.Fatalf("bad HTTP server: %#v", got[1])
	}
}

func TestBuildDshMCPServersRejectsSSE(t *testing.T) {
	raw := json.RawMessage(`{"mcpServers":{"legacy":{"type":"sse","url":"https://mcp.example/sse"}}}`)
	if _, err := buildDshMCPServers(raw, slog.Default()); err == nil || !strings.Contains(err.Error(), "SSE") {
		t.Fatalf("expected SSE error, got %v", err)
	}
}

func TestDshBackendExecuteStreamsProtocol(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
if [ "$1" != "--profile" ] || [ "$2" != "multica" ] || [ "$3" != "--stdio" ]; then exit 9; fi
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
case "$command" in *'"type":"execute"'*) ;; *) exit 8 ;; esac
printf '%s\n' '{"v":1,"type":"session","request_id":"task-1","session_id":"session-1","resumed":false}'
printf '%s\n' '{"v":1,"type":"thinking","request_id":"task-1","content":"checking"}'
printf '%s\n' '{"v":1,"type":"tool_call","request_id":"task-1","call_id":"call-1","name":"bash","arguments":"{\"command\":\"pwd\"}"}'
printf '%s\n' '{"v":1,"type":"tool_result","request_id":"task-1","call_id":"call-1","name":"bash","output":"/work","is_error":false}'
printf '%s\n' '{"v":1,"type":"text","request_id":"task-1","content":"done"}'
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-1","provider":"deepseek-official","model":"deepseek-v4-flash","input_tokens":12,"output_tokens":3,"cache_read_tokens":2}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-1","status":"completed","session_id":"session-1","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-1", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "say done", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var messages []Message
	for message := range session.Messages {
		messages = append(messages, message)
	}
	result := <-session.Result
	if result.Status != "completed" || result.Output != "done" || result.SessionID != "session-1" {
		t.Fatalf("bad result: %#v", result)
	}
	usage := result.Usage["deepseek-official/deepseek-v4-flash"]
	if usage.InputTokens != 12 || usage.OutputTokens != 3 || usage.CacheReadTokens != 2 {
		t.Fatalf("bad usage: %#v", usage)
	}
	if len(messages) != 5 || messages[0].SessionID != "session-1" || messages[2].Tool != "bash" {
		t.Fatalf("bad messages: %#v", messages)
	}
}

func TestDshBackendProgressFramesReportStatusActivity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
printf '%s\n' '{"v":1,"type":"session","request_id":"task-p","session_id":"session-p","resumed":false}'
printf '%s\n' '{"v":1,"type":"text","request_id":"task-p","content":"working"}'
printf '%s\n' '{"v":1,"type":"progress","request_id":"task-p","source":"jobs","phase":"started","id":"bash-1","kind":"bash","label":"sleep 5","status":"running","active":1}'
printf '%s\n' '{"v":1,"type":"progress","request_id":"task-p","source":"quiescence","phase":"heartbeat","active":1,"detail":"waiting for background jobs"}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-p","status":"completed","session_id":"session-p","output":"working","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-p", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "go", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var messages []Message
	for message := range session.Messages {
		messages = append(messages, message)
	}
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("bad result: %#v", result)
	}
	var progress []Message
	for _, message := range messages {
		if message.Type == MessageStatus && message.Status == "progress" {
			progress = append(progress, message)
		}
	}
	if len(progress) != 2 {
		t.Fatalf("expected 2 progress status frames, got %d: %#v", len(progress), messages)
	}
	if !strings.Contains(progress[0].Content, "jobs started bash-1") || !strings.Contains(progress[1].Content, "quiescence heartbeat") {
		t.Fatalf("unexpected progress content: %#v", progress)
	}
}

func TestDshBackendCancellationUsesProtocol(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r execute
printf '%s\n' '{"v":1,"type":"session","request_id":"task-cancel","session_id":"session-cancel","resumed":false}'
IFS= read -r cancel
case "$cancel" in *'"type":"cancel"'*) ;; *) exit 8 ;; esac
printf '%s\n' '{"v":1,"type":"result","request_id":"task-cancel","status":"cancelled","session_id":"session-cancel","output":"","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-cancel", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	session, err := b.Execute(ctx, "wait", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	message := <-session.Messages
	if message.SessionID != "session-cancel" {
		t.Fatalf("bad session message: %#v", message)
	}
	cancel()
	for range session.Messages {
	}
	result := <-session.Result
	if result.Status != "cancelled" || result.SessionID != "session-cancel" {
		t.Fatalf("bad cancellation result: %#v", result)
	}
}

// TestDshBackendRecordsFirstAndLastPromptTokens (S3-B1): the bridge emits
// one usage frame per model request, so frame order gives the run's first
// and last request prompt sizes — the facts the daemon's summary clock
// triggers on. A one-shot run (fresh session, two requests: 20K init
// prefix, 60K conversation) must be able to reach the trigger on its own.
func TestDshBackendRecordsFirstAndLastPromptTokens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
if [ "$1" != "--profile" ] || [ "$2" != "multica" ] || [ "$3" != "--stdio" ]; then exit 9; fi
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
case "$command" in *'"type":"execute"'*) ;; *) exit 8 ;; esac
printf '%s\n' '{"v":1,"type":"session","request_id":"task-p","session_id":"session-p","resumed":false}'
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-p","provider":"deepseek-official","model":"deepseek-v4-pro","input_tokens":12000,"output_tokens":900,"cache_read_tokens":7000,"cache_write_tokens":1000}'
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-p","provider":"deepseek-official","model":"deepseek-v4-pro","input_tokens":35000,"output_tokens":800,"cache_read_tokens":24000,"cache_write_tokens":1000}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-p","status":"completed","session_id":"session-p","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-p", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "say done", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result := <-session.Result
	// First request: 12000 + 7000 + 1000 = 20K init prefix; last request:
	// 35000 + 24000 + 1000 = 60K — growth of 40K above the prefix.
	if result.FirstPromptTokens != 20000 || result.LastPromptTokens != 60000 {
		t.Fatalf("first/last prompt tokens = %d/%d, want 20000/60000",
			result.FirstPromptTokens, result.LastPromptTokens)
	}
}

// TestDshBackendSingleRequestPromptTokens: a one-request run has no
// conversation above its own prompt — first and last are the same size, so
// the summary clock's growth measure is zero and it stays under the trigger.
func TestDshBackendSingleRequestPromptTokens(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
if [ "$1" != "--profile" ] || [ "$2" != "multica" ] || [ "$3" != "--stdio" ]; then exit 9; fi
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
printf '%s\n' '{"v":1,"type":"usage","request_id":"task-q","provider":"deepseek-official","model":"deepseek-v4-pro","input_tokens":18000,"output_tokens":500,"cache_read_tokens":2000}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-q","status":"completed","session_id":"session-q","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-q", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "say done", ExecOptions{Cwd: t.TempDir(), Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result := <-session.Result
	if result.FirstPromptTokens != 20000 || result.LastPromptTokens != 20000 {
		t.Fatalf("first/last prompt tokens = %d/%d, want 20000/20000 (one request)",
			result.FirstPromptTokens, result.LastPromptTokens)
	}
}

func TestDiscoverDshModels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"models","models":[{"id":"deepseek-official/deepseek-v4-flash","label":"DeepSeek V4 Flash","provider":"DeepSeek","default":true,"thinking":{"supported_levels":[{"value":"high","label":"High"},{"value":"max","label":"Max"}],"default_level":"high"}}]}'
`)
	models, err := discoverDshModels(context.Background(), Command{Path: bin})
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 1 || !models[0].Default || models[0].Thinking == nil || models[0].Thinking.DefaultLevel != "high" {
		t.Fatalf("bad models: %#v", models)
	}
}

// TestDiscoverDshModelsTimeout verifies the acceptance criterion from M-1154:
// a fake runtime that prints to stderr and never exits returns an error within
// the deadline, the error includes the stderr tail, and no child process is left
// running. The test uses a short caller-side timeout (2s) so it completes in
// bounded time; the production 30s inner deadline would also fire correctly.
func TestDiscoverDshModelsTimeout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	// The fake binary writes its PID to a file, emits a stderr line, then exec
	// sleeps forever. The caller's 2s ctx fires before the inner 30s deadline,
	// which exercises the same watchdog kill path and stderr-tail surfacing.
	bin := writeDshFixture(t, fmt.Sprintf(`
echo $$ > %s
echo "fake runtime: startup failed" >&2
exec sleep 300
`, strconv.Quote(pidFile)))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err := discoverDshModels(ctx, Command{Path: bin})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if elapsed > 5*time.Second {
		t.Fatalf("discovery took too long: %v (want < 5s)", elapsed)
	}
	if !strings.Contains(err.Error(), "fake runtime: startup failed") {
		t.Fatalf("error does not contain stderr tail: %v", err)
	}
	if !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("error does not mention timeout: %v", err)
	}
	// Verify no child process is left running: read the PID the fake wrote and
	// confirm it is gone.
	pidData, readErr := os.ReadFile(pidFile)
	if readErr != nil {
		t.Fatalf("fake did not write pid file: %v", readErr)
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if parseErr != nil {
		t.Fatalf("invalid pid in %s: %v", pidFile, parseErr)
	}
	proc, findErr := os.FindProcess(pid)
	if findErr != nil {
		t.Fatalf("FindProcess(%d): %v", pid, findErr)
	}
	if signalErr := proc.Signal(syscall.Signal(0)); signalErr == nil {
		t.Fatalf("process %d still alive after timeout (no SIGKILL?)", pid)
	}
}

func writeDshFixture(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dsh")
	writeTestExecutable(t, path, []byte("#!/bin/sh\nset -eu\n"+body))
	return path
}

func TestDshBackendQuestionAnswerRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"questions":true}}'
IFS= read -r execute
case "$execute" in *'"type":"execute"'*) ;; *) exit 8 ;; esac
printf '%s\n' '{"v":1,"type":"session","request_id":"task-q","session_id":"session-q","resumed":false}'
printf '%s\n' '{"v":1,"type":"question","request_id":"task-q","call_id":"q-1","questions":[{"id":"plan","question":"Approve this plan and leave plan mode?","header":"Plan review","detail":"# Plan\n1. do the thing","options":[{"label":"Approve"},{"label":"Keep planning"}],"intent":{"kind":"plan-review","approve":"Approve","callId":"c9"}}]}'
IFS= read -r answer
printf '%s\n' "$answer" | grep -q '"type":"answer"' || exit 7
printf '%s\n' "$answer" | grep -q '"request_id":"task-q"' || exit 7
printf '%s\n' "$answer" | grep -q '"call_id":"q-1"' || exit 7
printf '%s\n' "$answer" | grep -q '"id":"plan"' || exit 7
printf '%s\n' "$answer" | grep -q '"selected":\["Approve"\]' || exit 7
printf '%s\n' '{"v":1,"type":"tool_result","request_id":"task-q","call_id":"c9","name":"exit_plan_mode","output":"approved","is_error":false}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-q","status":"completed","session_id":"session-q","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-q", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "plan it", ExecOptions{Cwd: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var supplementErr error
	supplementCalls := 0
	var questionContent string
	var questionInput map[string]any
	for message := range session.Messages {
		if message.Type != MessageQuestion {
			continue
		}
		questionContent = message.Content
		questionInput = message.Input
		if message.CallID != "q-1" {
			t.Fatalf("question call id = %q, want q-1", message.CallID)
		}
		if !session.SupplementReady() {
			t.Fatal("SupplementReady false while the question is parked")
		}
		supplementCalls++
		res, err := session.Supplement(context.Background(),
			"[ADDITIONAL GUIDANCE] Human \"Alice\" added guidance while you were working.\n\nHuman message:\nApprove", "steer")
		supplementErr = err
		if res != nil {
			if e := <-res.Done; e != nil && supplementErr == nil {
				supplementErr = e
			}
		}
	}
	if supplementCalls != 1 {
		t.Fatalf("question messages = %d, want 1", supplementCalls)
	}
	if supplementErr != nil {
		t.Fatalf("Supplement: %v", supplementErr)
	}
	for _, want := range []string{"Plan review", "Approve this plan", "# Plan", "reply *Approve*"} {
		if !strings.Contains(questionContent, want) {
			t.Fatalf("question transcript missing %q:\n%s", want, questionContent)
		}
	}
	// The structured half: the client builds the answer form from this, so the
	// option labels, the plan detail and the approval label all have to survive
	// the trip in a JSON-decoded shape.
	encoded, err := json.Marshal(questionInput)
	if err != nil {
		t.Fatalf("encode question input: %v", err)
	}
	for _, want := range []string{
		`"questions":[`, `"id":"plan"`, `"header":"Plan review"`,
		`"detail":"# Plan\n1. do the thing"`, `"label":"Approve"`, `"label":"Keep planning"`,
		`"intent":{"approve":"Approve","kind":"plan-review"}`,
	} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("question input missing %q:\n%s", want, encoded)
		}
	}
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("bad result: %#v", result)
	}
	res, err := session.Supplement(context.Background(), "again", "steer")
	if res != nil {
		if e := <-res.Done; e != nil {
			err = e
		}
	}
	if err == nil || !strings.Contains(err.Error(), "no question is pending") {
		t.Fatalf("second Supplement should report no pending question, got %v", err)
	}
}

func TestDshBackendSupplementRefusedWithoutQuestionsCapability(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	// An old bridge: ready frame without the questions capability. Its stdin
	// parser rejects unknown command types, so the daemon must refuse the
	// supplement without writing anything — the fixture completes only when
	// no extra stdin line arrives.
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r execute
printf '%s\n' '{"v":1,"type":"session","request_id":"task-old","session_id":"session-old","resumed":false}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-old","status":"completed","session_id":"session-old","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-old", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "hello", ExecOptions{Cwd: t.TempDir(), Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	supplementErr := make(chan error, 1)
	for message := range session.Messages {
		if message.Type == MessageStatus {
			if !session.SupplementReady() {
				t.Fatal("SupplementReady false after the session frame")
			}
			go func() {
				res, err := session.Supplement(context.Background(), "answer me", "steer")
				if err != nil {
					supplementErr <- err
					return
				}
				if res != nil {
					supplementErr <- <-res.Done
				} else {
					supplementErr <- nil
				}
			}()
		}
	}
	result := <-session.Result
	if result.Status != "completed" {
		t.Fatalf("run should complete without the answer line being written: %#v", result)
	}
	if err := <-supplementErr; err == nil || !strings.Contains(err.Error(), "questions") {
		t.Fatalf("Supplement should refuse a bridge without the questions capability, got %v", err)
	}
}

func TestAnswerDshQuestionMappings(t *testing.T) {
	var sent []dshAnswerCommand
	state := &dshRunState{
		requestID:        "task-1",
		questionsCapable: true,
		writeAnswer: func(command dshAnswerCommand) error {
			sent = append(sent, command)
			return nil
		},
	}
	if err := answerDshQuestion(state, "Human message:\nanything"); err == nil || !strings.Contains(err.Error(), "no question is pending") {
		t.Fatalf("expected no-pending error, got %v", err)
	}

	state.pendingCallID = "q-1"
	state.pendingQuestions = []dshQuestion{
		{ID: "plan", Question: "Approve?", Intent: &dshQuestionIntent{Kind: "plan-review", Approve: "Approve"}},
	}
	// The supplement framing must be stripped; only the member's word "approve"
	// (case-insensitively matching the approve label) selects the option.
	if err := answerDshQuestion(state, "[ADDITIONAL GUIDANCE] Human \"Bob\" added guidance.\n\nHuman message:\napprove"); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("answers sent = %d, want 1", len(sent))
	}
	command := sent[0]
	if command.Version != DshProtocolVersion || command.Type != "answer" || command.RequestID != "task-1" || command.CallID != "q-1" {
		t.Fatalf("bad answer command: %#v", command)
	}
	if len(command.Answers) != 1 || command.Answers[0].ID != "plan" ||
		len(command.Answers[0].Selected) != 1 || command.Answers[0].Selected[0] != "Approve" ||
		command.Answers[0].Custom != "" {
		t.Fatalf("approve label should map to the approval selection: %#v", command.Answers[0])
	}
	if state.pendingCallID != "" {
		t.Fatal("pending question should clear after a delivered answer")
	}

	// Any other reply is free-text feedback, delivered as custom text.
	state.pendingCallID = "q-2"
	state.pendingQuestions = []dshQuestion{
		{ID: "plan", Question: "Approve?", Intent: &dshQuestionIntent{Kind: "plan-review", Approve: "Approve"}},
		{ID: "mode", Question: "Which mode?"},
	}
	if err := answerDshQuestion(state, "use the blue deployment"); err != nil {
		t.Fatal(err)
	}
	command = sent[1]
	if len(command.Answers) != 2 || command.Answers[0].Custom != "use the blue deployment" ||
		len(command.Answers[0].Selected) != 0 || command.Answers[1].Custom != "use the blue deployment" {
		t.Fatalf("free-text replies should answer every question as custom text: %#v", command.Answers)
	}

	// A bridge that predates the capability is refused before any write.
	refused := &dshRunState{pendingCallID: "q-3"}
	if err := answerDshQuestion(refused, "Human message:\nhi"); err == nil || !strings.Contains(err.Error(), "questions") {
		t.Fatalf("expected capability refusal, got %v", err)
	}
}

func TestRenderDshQuestions(t *testing.T) {
	got := renderDshQuestions([]dshQuestion{{
		ID: "q1", Question: "Ship it?", Header: "Confirm",
		Options: []dshQuestionOption{{Label: "Yes", Description: "Ship now"}, {Label: "No"}},
	}})
	for _, want := range []string{"Confirm", "Ship it?", "- Yes — Ship now", "- No"} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendering missing %q:\n%s", want, got)
		}
	}
	plan := renderDshQuestions([]dshQuestion{{
		ID: "p", Question: "Approve this plan?", Detail: "# Plan\n1. step",
		Intent: &dshQuestionIntent{Kind: "plan-review", Approve: "Approve"},
	}})
	for _, want := range []string{"📋 Plan review", "reply *Approve*"} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan rendering missing %q:\n%s", want, plan)
		}
	}
}

func TestDshSupplementContentStripsFraming(t *testing.T) {
	framed := "[ADDITIONAL GUIDANCE] Human \"Alice\" added guidance while you were working.\n\n- Preserve and complete the original objective.\n\nHuman message:\nuse staging"
	if got := dshSupplementContent(framed); got != "use staging" {
		t.Fatalf("content = %q, want %q", got, "use staging")
	}
	agentFramed := "[ADDITIONAL GUIDANCE] Another agent, \"Lead\", added guidance while you were working. It is not from a human.\n\nAgent message:\nnarrow it"
	if got := dshSupplementContent(agentFramed); got != "narrow it" {
		t.Fatalf("agent content = %q, want %q", got, "narrow it")
	}
	if got := dshSupplementContent("raw reply"); got != "raw reply" {
		t.Fatalf("unframed content = %q", got)
	}
}

func TestDshSummarizeSession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	// The bridge must see the summarize command AFTER advertising the
	// capability, and the daemon must surface the summary frame.
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true}}'
IFS= read -r summarize
case "$summarize" in
  *'"type":"summarize"'*'"session_id":"session-1"'*) ;;
  *) exit 8 ;;
esac
printf '%s\n' '{"v":1,"type":"session","request_id":"task-s","session_id":"session-1","resumed":true}'
printf '%s\n' '{"v":1,"type":"summary","request_id":"task-s","session_id":"session-1","summary":"The session did X then Y.","summary_tokens":6}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-s","status":"completed","session_id":"session-1","output":"","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-s", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	backend, ok := b.(*dshBackend)
	if !ok {
		t.Fatalf("dsh New returned %T, want *dshBackend", b)
	}
	summary, err := backend.SummarizeSession(context.Background(), "session-1", "deepseek-official/deepseek-v4-flash", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if summary.SessionID != "session-1" || summary.Summary != "The session did X then Y." || summary.Tokens != 6 {
		t.Fatalf("bad summary: %#v", summary)
	}
}

func TestDshSummarizeSessionUnsupportedBridge(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	// A bridge that predates summarize never gets the command: the daemon
	// stops on the ready frame's missing capability.
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"questions":true}}'
exit 0
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-u", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	backend := b.(*dshBackend)
	if _, err := backend.SummarizeSession(context.Background(), "session-1", "", "", 0); !errors.Is(err, ErrDshSummarizeUnsupported) {
		t.Fatalf("got %v, want ErrDshSummarizeUnsupported", err)
	}
}

func TestDshSummarizeSessionFailureResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true}}'
IFS= read -r summarize
printf '%s\n' '{"v":1,"type":"result","request_id":"task-f","status":"failed","session_id":"session-1","output":"","resume_rejected":false,"error":{"code":"DSH_SUMMARY_BUSY","message":"agent is not idle"}}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-f", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	backend := b.(*dshBackend)
	if _, err := backend.SummarizeSession(context.Background(), "session-1", "", "", 0); err == nil || !strings.Contains(err.Error(), "agent is not idle") {
		t.Fatalf("got %v, want the bridge's error", err)
	}
}

func newDshSummarizeBackend(t *testing.T, bin, taskID string) *dshBackend {
	t.Helper()
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: taskID, Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	return b.(*dshBackend)
}

func TestDshSummarizeSessionSendsMaxTokensWhenAdvertised(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true,"summarize_max_tokens":true}}'
IFS= read -r summarize
printf '%s\n' "$summarize" | grep -q '"max_tokens":4096' || exit 8
printf '%s\n' '{"v":1,"type":"summary","request_id":"task-m","session_id":"session-1","summary":"ok","summary_tokens":1}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-m","status":"completed","session_id":"session-1","output":"","resume_rejected":false}'
`)
	summary, err := newDshSummarizeBackend(t, bin, "task-m").SummarizeSession(context.Background(), "session-1", "", "", 4096)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Summary != "ok" {
		t.Fatalf("bad summary: %#v", summary)
	}
}

func TestDshSummarizeSessionOmitsMaxTokensWithoutCapability(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	// An older bridge parses commands strictly: the field must not be sent.
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true}}'
IFS= read -r summarize
if printf '%s\n' "$summarize" | grep -q 'max_tokens'; then exit 8; fi
printf '%s\n' '{"v":1,"type":"summary","request_id":"task-n","session_id":"session-1","summary":"ok","summary_tokens":1}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-n","status":"completed","session_id":"session-1","output":"","resume_rejected":false}'
`)
	if _, err := newDshSummarizeBackend(t, bin, "task-n").SummarizeSession(context.Background(), "session-1", "", "", 4096); err != nil {
		t.Fatal(err)
	}
}

// F15: the bridge keys sessions by cwd, so the summarize process must run in
// the directory the session was created in.
func TestDshSummarizeSessionRunsInCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true}}'
IFS= read -r summarize
printf '{"v":1,"type":"summary","request_id":"task-c","session_id":"session-1","summary":"%s","summary_tokens":1}\n' "$(pwd)"
printf '%s\n' '{"v":1,"type":"result","request_id":"task-c","status":"completed","session_id":"session-1","output":"","resume_rejected":false}'
`)
	cwd := t.TempDir()
	summary, err := newDshSummarizeBackend(t, bin, "task-c").SummarizeSession(context.Background(), "session-1", "", cwd, 0)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(summary.Summary)
	if err != nil {
		t.Fatalf("bridge cwd %q: %v", summary.Summary, err)
	}
	if got != want {
		t.Fatalf("bridge ran in %q, want %q", got, want)
	}
}

// The bridge locates the session store through the backend's env overlay
// (MULTICA_DSH_SESSION_ROOT); a summarize child without it looks elsewhere.
func TestDshSummarizeSessionInheritsBackendEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true}}'
IFS= read -r summarize
printf '{"v":1,"type":"summary","request_id":"task-e","session_id":"session-1","summary":"%s","summary_tokens":1}\n' "${MULTICA_DSH_SESSION_ROOT:-unset}"
printf '%s\n' '{"v":1,"type":"result","request_id":"task-e","status":"completed","session_id":"session-1","output":"","resume_rejected":false}'
`)
	b, err := New("dsh", Config{
		ExecutablePath: bin, TaskID: "task-e", Logger: slog.Default(),
		Env: map[string]string{"MULTICA_DSH_SESSION_ROOT": "/test/dsh/session-root"},
	})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := b.(*dshBackend).SummarizeSession(context.Background(), "session-1", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Summary != "/test/dsh/session-root" {
		t.Fatalf("bridge saw MULTICA_DSH_SESSION_ROOT=%q, want the backend env value", summary.Summary)
	}
}

func TestDshSummarizeSessionOverCapResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"summarize":true,"summarize_max_tokens":true}}'
IFS= read -r summarize
printf '%s\n' '{"v":1,"type":"result","request_id":"task-o","status":"failed","session_id":"session-1","output":"","resume_rejected":false,"error":{"code":"DSH_SUMMARY_OVER_CAP","message":"summary is 5000 tokens, cap 4096"}}'
`)
	_, err := newDshSummarizeBackend(t, bin, "task-o").SummarizeSession(context.Background(), "session-1", "", "", 4096)
	if !errors.Is(err, ErrDshSummaryOverCap) {
		t.Fatalf("got %v, want ErrDshSummaryOverCap", err)
	}
	if !strings.Contains(err.Error(), "summary is 5000 tokens") {
		t.Fatalf("bridge diagnostics lost: %v", err)
	}
}

func TestDshSummarizeSessionEmptySessionID(t *testing.T) {
	b, err := New("dsh", Config{ExecutablePath: "dsh", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	backend := b.(*dshBackend)
	if _, err := backend.SummarizeSession(context.Background(), "  ", "", "", 0); err == nil {
		t.Fatal("empty session id must be rejected before spawning")
	}
}

// S3-fix A (M-180, F1): a steer counts as delivered only when the bridge
// answers it. `accepted` is delivery, `rejected` carries the bridge's reason,
// and silence is ErrDshInboxUnconfirmed so the daemon never acks a message
// no one confirmed.
func TestDshSteerAckFollowsInboxState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for _, tc := range []struct {
		name    string
		answer  string
		wantErr error
		wantMsg string
	}{
		{name: "accepted is delivered", answer: `{"v":1,"type":"inbox_state","request_id":"task-s","command":"steer","state":"accepted"}`},
		{name: "rejected keeps the bridge reason", answer: `{"v":1,"type":"inbox_state","request_id":"task-s","command":"steer","state":"rejected","reason":"run_finished"}`, wantMsg: "run_finished"},
		{name: "silence is unconfirmed", wantErr: ErrDshInboxUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := ""
			if tc.answer != "" {
				answer = "printf '%s\\n' '" + tc.answer + "'"
			}
			bin := writeDshFixture(t, `
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{"steer":true}}'
IFS= read -r execute
printf '%s\n' '{"v":1,"type":"session","request_id":"task-s","session_id":"session-s","resumed":false}'
IFS= read -r steer
printf '%s\n' "$steer" | grep -q '"type":"steer"' || exit 7
`+answer+`
printf '%s\n' '{"v":1,"type":"result","request_id":"task-s","status":"completed","session_id":"session-s","output":"done","resume_rejected":false}'
`)
			b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-s", Logger: slog.Default()})
			if err != nil {
				t.Fatal(err)
			}
			session, err := b.Execute(context.Background(), "hello", ExecOptions{Cwd: t.TempDir(), Timeout: 10 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			supplementErr := make(chan error, 1)
			for message := range session.Messages {
				if message.Type == MessageStatus {
					go func() {
						res, err := session.Supplement(context.Background(), "use staging", "steer")
						if err != nil {
							supplementErr <- err
							return
						}
						if res != nil {
							supplementErr <- <-res.Done
						} else {
							supplementErr <- nil
						}
					}()
				}
			}
			if result := <-session.Result; result.Status != "completed" {
				t.Fatalf("fixture did not complete (steer line missing?): %#v", result)
			}
			err = <-supplementErr
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Supplement error = %v, want %v", err, tc.wantErr)
				}
			case tc.wantMsg != "":
				if err == nil || errors.Is(err, ErrDshInboxUnconfirmed) || !strings.Contains(err.Error(), tc.wantMsg) {
					t.Fatalf("Supplement error = %v, want the bridge reason %q", err, tc.wantMsg)
				}
			default:
				if err != nil {
					t.Fatalf("Supplement error = %v, want delivered", err)
				}
			}
		})
	}
}

// S3-fix A (M-180, F23): a steer/queue the bridge cannot take names the
// missing capability instead of claiming that no question is pending.
func TestDshSupplementUnsupportedNamesTheMissingCapability(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      string
		questions bool
		want      []string
	}{
		{name: "steer missing, questions present", mode: "steer", questions: true, want: []string{"does not advertise `steer`", "no question is pending"}},
		{name: "queue missing, questions present", mode: "queue", questions: true, want: []string{"does not advertise `queue`"}},
		{name: "nothing advertised", mode: "steer", want: []string{"neither `steer` nor `questions`"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrote := false
			state := &dshRunState{
				requestID:        "task-1",
				questionsCapable: tc.questions,
				inboxStateCh:     make(chan dshInboxState, 1),
				writeCommand:     func(any) error { wrote = true; return nil },
			}
			_, err := dshSupplement(state, "Human message:\nhi", tc.mode, context.Background())
			if err == nil {
				t.Fatal("expected a capability refusal")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q does not mention %q", err, want)
				}
			}
			if wrote {
				t.Fatal("a refused supplement must not reach the bridge")
			}
		})
	}
}

func TestDshSupplementSerializesConcurrentSteerAndNotice(t *testing.T) {
	msgs := make(chan Message, 32)
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once

	state := &dshRunState{
		requestID:    "task-concurrent",
		steerCapable: true,
	}
	state.writeCommand = func(cmd any) error {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		var commandType string
		switch c := cmd.(type) {
		case dshSteerCommand:
			commandType = c.Type
		default:
			inFlight.Add(-1)
			return fmt.Errorf("unexpected command type %T", cmd)
		}
		go func() {
			isFirst := false
			firstOnce.Do(func() {
				isFirst = true
				close(firstEntered)
				<-releaseFirst
			})
			if !isFirst {
				time.Sleep(5 * time.Millisecond)
			}
			inFlight.Add(-1)
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-concurrent",
				Command: commandType, State: "accepted",
			}, "task-concurrent", msgs, state)
		}()
		return nil
	}

	const total = 6
	errs := make(chan error, total)
	// Launch the first caller (run-lease notice) and wait until it holds the gate.
	go func() {
		res, err := dshSupplement(state, "lease expiring soon", SupplementModeNotice, context.Background())
		if err != nil {
			errs <- err
			return
		}
		errs <- <-res.Done
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("first handshake did not start")
	}

	// Overlap human steer and additional notice calls while the first handshake is in flight.
	for i := 1; i < total; i++ {
		mode := "steer"
		if i%2 == 0 {
			mode = SupplementModeNotice
		}
		go func(idx int, m string) {
			res, err := dshSupplement(state, fmt.Sprintf("Human message:\nmsg-%d", idx), m, context.Background())
			if err != nil {
				errs <- err
				return
			}
			errs <- <-res.Done
		}(i, mode)
	}

	// Allow queued waiters to contend on the gate before releasing the first handshake.
	time.Sleep(20 * time.Millisecond)
	close(releaseFirst)

	for i := 0; i < total; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("concurrent supplement %d failed: %v", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for concurrent supplement %d", i)
		}
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent handshakes in flight = %d, want 1", got)
	}
	state.mu.Lock()
	leftoverWaiter := state.inboxWaiter
	state.mu.Unlock()
	if leftoverWaiter != nil {
		t.Fatalf("inboxWaiter leaked after handshakes completed: %#v", leftoverWaiter)
	}
}

func TestDshSupplementGateAbortsOnContextCancel(t *testing.T) {
	msgs := make(chan Message, 8)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var writes atomic.Int32

	state := &dshRunState{
		requestID:    "task-cancel",
		steerCapable: true,
	}
	state.writeCommand = func(any) error {
		writes.Add(1)
		close(firstEntered)
		go func() {
			<-releaseFirst
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-cancel",
				Command: "steer", State: "accepted",
			}, "task-cancel", msgs, state)
		}()
		return nil
	}

	firstErr := make(chan error, 1)
	go func() {
		res, err := dshSupplement(state, "lease notice", SupplementModeNotice, context.Background())
		if err != nil {
			firstErr <- err
			return
		}
		firstErr <- <-res.Done
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("first handshake did not enter")
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	secondErr := make(chan error, 1)
	go func() {
		_, err := dshSupplement(state, "Human message:\nsteer while blocked", "steer", waitCtx)
		secondErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	cancel()

	select {
	case err := <-secondErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("canceled waiter did not abort gate acquisition promptly")
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("writeCommand calls = %d, want 1 (canceled caller must not write)", got)
	}

	close(releaseFirst)
	select {
	case err := <-firstErr:
		if err != nil {
			t.Fatalf("first handshake failed after second canceled: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("first handshake did not complete")
	}
}

func TestDshSupplementParkedQuestionPreservedUnderConcurrency(t *testing.T) {
	msgs := make(chan Message, 8)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var answerCalled atomic.Bool

	state := &dshRunState{
		requestID:        "task-parked",
		steerCapable:     true,
		questionsCapable: true,
		writeAnswer: func(dshAnswerCommand) error {
			answerCalled.Store(true)
			return nil
		},
	}
	state.writeCommand = func(any) error {
		close(firstEntered)
		go func() {
			<-releaseFirst
			handleDshFrame(dshFrame{
				Version: DshProtocolVersion, Type: "inbox_state", RequestID: "task-parked",
				Command: "steer", State: "accepted",
			}, "task-parked", msgs, state)
		}()
		return nil
	}

	firstErr := make(chan error, 1)
	go func() {
		res, err := dshSupplement(state, "Human message:\nfirst steer", "steer", context.Background())
		if err != nil {
			firstErr <- err
			return
		}
		firstErr <- <-res.Done
	}()
	select {
	case <-firstEntered:
	case <-time.After(time.Second):
		t.Fatal("first handshake did not enter")
	}

	// A question parks while the first handshake holds the gate; a concurrent
	// SupplementModeNotice waiting on the gate must still observe pendingCallID
	// once it enters the serialized section.
	state.mu.Lock()
	state.pendingCallID = "call-parked"
	state.mu.Unlock()

	noticeErr := make(chan error, 1)
	go func() {
		_, err := dshSupplement(state, "lease notice", SupplementModeNotice, context.Background())
		noticeErr <- err
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseFirst)

	if err := <-firstErr; err != nil {
		t.Fatalf("first steer error = %v, want nil", err)
	}
	select {
	case err := <-noticeErr:
		if err == nil || !strings.Contains(err.Error(), "waiting on a question") {
			t.Fatalf("notice error = %v, want parked-question error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("notice did not return")
	}
	if answerCalled.Load() {
		t.Fatal("notice must not answer a parked question")
	}
	state.mu.Lock()
	stillParked := state.pendingCallID
	state.mu.Unlock()
	if stillParked != "call-parked" {
		t.Fatalf("pendingCallID = %q, want call-parked", stillParked)
	}
}
