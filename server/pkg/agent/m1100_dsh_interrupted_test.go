package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// M-1100: an interrupted DSH result frame surfaces as failed, names the
// process exit, preserves the session id (from the frame or run state),
// and reports exactly the tool calls still unfinished.
func TestM1100HandleDshFrameInterrupted(t *testing.T) {
	msgs := make(chan Message, 32)

	// Zero tool calls before the interrupt.
	state := &dshRunState{requestID: "task-i1", sessionID: "sess-state-1", inboxStateCh: make(chan dshInboxState, 16)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-i1",
		Status: "interrupted",
	}, "task-i1", msgs, state)
	state.mu.Lock()
	res := state.result
	state.mu.Unlock()
	if res == nil {
		t.Fatal("zero-tool interrupt: result is nil")
	}
	if res.Status != "failed" {
		t.Errorf("zero-tool interrupt: Status = %q, want failed", res.Status)
	}
	if !res.NoToolCallsStarted {
		t.Errorf("zero-tool interrupt: NoToolCallsStarted = false, want true")
	}
	if len(res.UnfinishedToolCalls) != 0 {
		t.Errorf("zero-tool interrupt: UnfinishedToolCalls = %v, want empty", res.UnfinishedToolCalls)
	}
	if res.SessionID != "sess-state-1" {
		t.Errorf("zero-tool interrupt: SessionID = %q, want sess-state-1 (backfilled from run state)", res.SessionID)
	}
	if !strings.Contains(res.Error, "dsh process exited") || !strings.Contains(res.Error, "session_id=sess-state-1") {
		t.Errorf("zero-tool interrupt: Error = %q, want process-exit naming + session evidence", res.Error)
	}

	// Live @multica-ai/dsh-runtime shape: status failed, stop_reason
	// interrupted, error DSH_TURN_FAILED, no session id on the frame.
	// One tool call completed, one is still unfinished.
	state2 := &dshRunState{requestID: "task-i2", sessionID: "sess-live-2", inboxStateCh: make(chan dshInboxState, 16)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_call", RequestID: "task-i2",
		CallID: "call-done", Name: "read_file",
	}, "task-i2", msgs, state2)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_result", RequestID: "task-i2",
		CallID: "call-done", Name: "read_file", Output: "ok",
	}, "task-i2", msgs, state2)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_call", RequestID: "task-i2",
		CallID: "call-open", Name: "bash",
	}, "task-i2", msgs, state2)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-i2",
		Status: "failed", StopReason: "interrupted",
		Error: &dshWireError{Code: "DSH_TURN_FAILED", Message: "DSH turn ended with interrupted"},
	}, "task-i2", msgs, state2)
	state2.mu.Lock()
	res2 := state2.result
	state2.mu.Unlock()
	if res2 == nil {
		t.Fatal("live-shape interrupt: result is nil")
	}
	if res2.Status != "failed" {
		t.Errorf("live-shape interrupt: Status = %q, want failed", res2.Status)
	}
	if res2.NoToolCallsStarted {
		t.Errorf("live-shape interrupt: NoToolCallsStarted = true, want false")
	}
	if len(res2.UnfinishedToolCalls) != 1 || res2.UnfinishedToolCalls[0] != "bash (call-open)" {
		t.Errorf("live-shape interrupt: UnfinishedToolCalls = %v, want [bash (call-open)] (completed call excluded)", res2.UnfinishedToolCalls)
	}
	if res2.SessionID != "sess-live-2" {
		t.Errorf("live-shape interrupt: SessionID = %q, want sess-live-2", res2.SessionID)
	}
	if !strings.Contains(res2.Error, "DSH_TURN_FAILED: DSH turn ended with interrupted") ||
		!strings.Contains(res2.Error, "session_id=sess-live-2") ||
		!strings.Contains(res2.Error, "unfinished_tool_calls=[bash (call-open)]") {
		t.Errorf("live-shape interrupt: Error = %q, want bridge error + session + unfinished evidence", res2.Error)
	}
}

// TestM1100DshCrashFallbackResult pins the synthetic mid-execute
// subprocess-death regression: no result frame at all. The fallback must
// classify-ready (turn-interrupted witnesses), carry the no-tool
// evidence, and name unfinished calls — never a bare unknown failure.
func TestM1100DshCrashFallbackResult(t *testing.T) {
	// Died after starting a tool call, ready session present.
	state := &dshRunState{
		ready: true, sessionID: "sess-crash", toolCallsStarted: true,
		pendingToolCalls: map[string]string{"call-9": "bash"},
		pendingCallOrder: []string{"call-9"},
	}
	res := dshCrashFallbackResult(state, time.Minute, nil, nil, errors.New("exit status 137"))
	if res.Status != "failed" {
		t.Errorf("crash after tool call: Status = %q, want failed", res.Status)
	}
	if res.NoToolCallsStarted {
		t.Errorf("crash after tool call: NoToolCallsStarted = true, want false")
	}
	if len(res.UnfinishedToolCalls) != 1 || res.UnfinishedToolCalls[0] != "bash (call-9)" {
		t.Errorf("crash after tool call: UnfinishedToolCalls = %v, want [bash (call-9)]", res.UnfinishedToolCalls)
	}
	if !strings.Contains(res.Error, "dsh process exited mid-turn (turn interrupted)") ||
		!strings.Contains(res.Error, "session_id=sess-crash") ||
		!strings.Contains(res.Error, "unfinished_tool_calls=[bash (call-9)]") {
		t.Errorf("crash after tool call: Error = %q, want interrupted naming + evidence", res.Error)
	}

	// Died before any tool call: clean zero-tool evidence.
	state2 := &dshRunState{ready: true, sessionID: "sess-clean"}
	res2 := dshCrashFallbackResult(state2, time.Minute, nil, nil, nil)
	if !res2.NoToolCallsStarted {
		t.Errorf("crash before tool calls: NoToolCallsStarted = false, want true")
	}
	if len(res2.UnfinishedToolCalls) != 0 {
		t.Errorf("crash before tool calls: UnfinishedToolCalls = %v, want empty", res2.UnfinishedToolCalls)
	}
	if !strings.Contains(res2.Error, "dsh exited without a terminal result") {
		t.Errorf("crash before tool calls: Error = %q, want terminal-result witness", res2.Error)
	}

	// Timeout/cancel keep their own shapes with no interrupted evidence.
	res3 := dshCrashFallbackResult(state, time.Minute, context.DeadlineExceeded, nil, nil)
	if res3.Status != "timeout" || res3.NoToolCallsStarted || len(res3.UnfinishedToolCalls) != 0 {
		t.Errorf("timeout crash: got status=%q noTools=%v unfinished=%v, want timeout/false/empty",
			res3.Status, res3.NoToolCallsStarted, res3.UnfinishedToolCalls)
	}
	res4 := dshCrashFallbackResult(state, time.Minute, context.Canceled, nil, nil)
	if res4.Status != "cancelled" || res4.NoToolCallsStarted || len(res4.UnfinishedToolCalls) != 0 {
		t.Errorf("cancel crash: got status=%q noTools=%v unfinished=%v, want cancelled/false/empty",
			res4.Status, res4.NoToolCallsStarted, res4.UnfinishedToolCalls)
	}

	// Protocol mismatch / pre-ready death are NOT interrupted turns:
	// plain errors, no interrupted prefix, no tool evidence — even when
	// a pending call was recorded.
	protoState := &dshRunState{
		ready: true, sessionID: "sess-proto", toolCallsStarted: true, protocolError: "dsh returned unsupported protocol version 99",
		pendingToolCalls: map[string]string{"call-1": "bash"}, pendingCallOrder: []string{"call-1"},
	}
	res5 := dshCrashFallbackResult(protoState, time.Minute, nil, nil, nil)
	if res5.Error != "dsh returned unsupported protocol version 99" {
		t.Errorf("protocol crash: Error = %q, want the plain protocol error", res5.Error)
	}
	if res5.NoToolCallsStarted || len(res5.UnfinishedToolCalls) != 0 {
		t.Errorf("protocol crash: got noTools=%v unfinished=%v, want false/empty", res5.NoToolCallsStarted, res5.UnfinishedToolCalls)
	}

	notReady := &dshRunState{ready: false, sessionID: "sess-boot"}
	res6 := dshCrashFallbackResult(notReady, time.Minute, nil, nil, errors.New("exit status 1"))
	if res6.Error != "dsh exited before the runtime protocol became ready" {
		t.Errorf("pre-ready crash: Error = %q, want the plain boot-failure text", res6.Error)
	}
	if res6.NoToolCallsStarted || len(res6.UnfinishedToolCalls) != 0 {
		t.Errorf("pre-ready crash: got noTools=%v unfinished=%v, want false/empty", res6.NoToolCallsStarted, res6.UnfinishedToolCalls)
	}
}

// TestM1100ToolResultWithoutCallIDClearsPending pins the name-fallback
// keying: a tool_call/result pair without call ids still matches up, so
// a later interrupt does not report the completed call as unfinished.
func TestM1100ToolResultWithoutCallIDClearsPending(t *testing.T) {
	msgs := make(chan Message, 32)
	state := &dshRunState{requestID: "task-nc", sessionID: "sess-nc", inboxStateCh: make(chan dshInboxState, 16)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_call", RequestID: "task-nc", Name: "bash",
	}, "task-nc", msgs, state)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_result", RequestID: "task-nc", Name: "bash", Output: "ok",
	}, "task-nc", msgs, state)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-nc", Status: "interrupted",
	}, "task-nc", msgs, state)
	state.mu.Lock()
	res := state.result
	state.mu.Unlock()
	if res == nil {
		t.Fatal("no-call-id interrupt: result is nil")
	}
	if len(res.UnfinishedToolCalls) != 0 {
		t.Errorf("no-call-id interrupt: UnfinishedToolCalls = %v, want empty (result cleared by name)", res.UnfinishedToolCalls)
	}
	if res.NoToolCallsStarted {
		t.Errorf("no-call-id interrupt: NoToolCallsStarted = true, want false (a tool call did start)")
	}
}
