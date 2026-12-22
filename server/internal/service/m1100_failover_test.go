package service

import (
	"testing"

	"github.com/multica-ai/multica/server/pkg/taskfailure"
)

// M-1100: process_failure (the reason an interrupted DSH turn classifies
// to) is a runtime-down failure, so tierFailoverEligible admits it.
func TestM1100ProcessFailureIsRuntimeDownReason(t *testing.T) {
	if !tierRuntimeDownReasons[taskfailure.ReasonAgentProcessFailure.String()] {
		t.Fatal("ReasonAgentProcessFailure missing from tierRuntimeDownReasons; interrupted turns would dead-stop instead of failing over")
	}
}
