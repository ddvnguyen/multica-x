package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestMmxWakeupGuardOffStateAndErrorMessage(t *testing.T) {
	if !strings.Contains(ErrWakeupCreatorNotAllowed.Error(), "wake_orchestrator") {
		t.Fatalf("guard error must point to wake_orchestrator, got: %q", ErrWakeupCreatorNotAllowed.Error())
	}
	flags := featureflag.NewService(nil) // nil DB => defaults; MmxOrchestratorWake defaults false
	svc := &IssueWakeupService{
		Tasks: &TaskService{FeatureFlags: flags},
	}
	if featureflags.MmxOrchestratorWakeEnabled(context.Background(), flags) {
		t.Fatal("MmxOrchestratorWake must default OFF")
	}
	if err := svc.mmxWakeupCreatorAllowed(context.Background(), nil, nil, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		t.Fatalf("off-state guard must be a no-op, got: %v", err)
	}
}
