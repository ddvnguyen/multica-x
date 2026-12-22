package agent

import (
	"testing"
)

func TestM1089HandleDshFrameResumeRejected(t *testing.T) {
	msgs := make(chan Message, 16)
	// Case 1: DSH_RESUME_REJECTED without "already owned by" -> permanent.
	state := &dshRunState{requestID: "task-r", inboxStateCh: make(chan dshInboxState, 16)}
	frame := dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-r",
		Status: "error", Error: &dshWireError{Code: "DSH_RESUME_REJECTED", Message: "session rejected"},
	}
	handleDshFrame(frame, "task-r", msgs, state)
	state.mu.Lock()
	res := state.result
	state.mu.Unlock()
	if res == nil || !res.ResumeRejected || res.ResumeRejectedTransient {
		t.Fatalf("case1: got ResumeRejected=%v transient=%v, want permanent rejected", res.ResumeRejected, res.ResumeRejectedTransient)
	}

	// Case 2: with "already owned by" -> transient.
	state2 := &dshRunState{requestID: "task-r2", inboxStateCh: make(chan dshInboxState, 16)}
	frame2 := dshFrame{
		Version: DshProtocolVersion, Type: "result", RequestID: "task-r2",
		Status: "error", Error: &dshWireError{Code: "DSH_RESUME_REJECTED", Message: "session already owned by other"},
	}
	handleDshFrame(frame2, "task-r2", msgs, state2)
	state2.mu.Lock()
	res2 := state2.result
	state2.mu.Unlock()
	if res2 == nil || res2.ResumeRejected || !res2.ResumeRejectedTransient {
		t.Fatalf("case2: got ResumeRejected=%v transient=%v, want transient", res2.ResumeRejected, res2.ResumeRejectedTransient)
	}
}
