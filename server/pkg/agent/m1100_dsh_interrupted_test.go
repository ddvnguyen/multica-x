package agent

import (
	"strings"
	"testing"
)

// M-1100: an interrupted DSH result frame must surface as failed with the
// interrupt named, the session id preserved, and NoToolCallsStarted
// reflecting whether any tool_call frame preceded it.
func TestM1100HandleDshFrameInterrupted(t *testing.T) {
	msgs := make(chan Message, 32)

	// Zero tool calls before the interrupt.
	state := &dshRunState{requestID: "task-i1", inboxStateCh: make(chan dshInboxState, 16)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-i1",
		SessionID: "sess-i1", Status: "interrupted",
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
	if res.SessionID != "sess-i1" {
		t.Errorf("zero-tool interrupt: SessionID = %q, want sess-i1", res.SessionID)
	}
	if !strings.Contains(res.Error, "interrupted") {
		t.Errorf("zero-tool interrupt: Error = %q, want it to name the interrupt", res.Error)
	}

	// A tool call started before the interrupt: side effects may exist.
	state2 := &dshRunState{requestID: "task-i2", inboxStateCh: make(chan dshInboxState, 16)}
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "tool_call", RequestID: "task-i2",
		CallID: "call-1", Name: "bash",
	}, "task-i2", msgs, state2)
	handleDshFrame(dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-i2",
		SessionID: "sess-i2", StopReason: "interrupted",
		Error: &dshWireError{Code: "INTERRUPTED", Message: "process exited"},
	}, "task-i2", msgs, state2)
	state2.mu.Lock()
	res2 := state2.result
	state2.mu.Unlock()
	if res2 == nil {
		t.Fatal("tool interrupt: result is nil")
	}
	if res2.Status != "failed" {
		t.Errorf("tool interrupt: Status = %q, want failed", res2.Status)
	}
	if res2.NoToolCallsStarted {
		t.Errorf("tool interrupt: NoToolCallsStarted = true, want false (tool_call preceded interrupt)")
	}
	if res2.SessionID != "sess-i2" {
		t.Errorf("tool interrupt: SessionID = %q, want sess-i2", res2.SessionID)
	}
}
