package agent

import (
	"context"
	"testing"
)

func TestDshNoticeNeverAnswersAPendingQuestion(t *testing.T) {
	state := &dshRunState{pendingCallID: "call-1", questionsCapable: true}
	state.writeAnswer = func(dshAnswerCommand) error {
		t.Fatal("the notice was sent as the answer")
		return nil
	}
	if _, err := dshSupplement(state, "time is up", SupplementModeNotice, context.Background()); err == nil {
		t.Fatal("notice accepted while a question is pending")
	}
	if state.pendingCallID != "call-1" {
		t.Fatalf("pending question = %q", state.pendingCallID)
	}
}
