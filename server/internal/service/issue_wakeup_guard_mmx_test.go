package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

type orchestratorCfgRow struct {
	agentID pgtype.UUID
	err     error
}

func (r orchestratorCfgRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*pgtype.UUID)) = r.agentID
	return nil
}

type orchestratorCfgDBTX struct {
	orchestratorID pgtype.UUID
	err            error
}

func (d orchestratorCfgDBTX) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag(""), nil
}
func (d orchestratorCfgDBTX) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected Query")
}
func (d orchestratorCfgDBTX) QueryRow(context.Context, string, ...any) pgx.Row {
	return orchestratorCfgRow{agentID: d.orchestratorID, err: d.err}
}

func TestMmxWakeupGuardDefaultOnKillSwitchAndErrorMessage(t *testing.T) {
	if !strings.Contains(ErrWakeupCreatorNotAllowed.Error(), "wake_orchestrator") {
		t.Fatalf("creator guard error must point to wake_orchestrator, got: %q", ErrWakeupCreatorNotAllowed.Error())
	}
	if !strings.Contains(ErrWakeupTargetNotOrchestrator.Error(), "wake_orchestrator") {
		t.Fatalf("target guard error must point to wake_orchestrator, got: %q", ErrWakeupTargetNotOrchestrator.Error())
	}
	if !errors.Is(ErrWakeupTargetNotOrchestrator, ErrWakeupAgentNotInvocable) {
		t.Fatalf("target guard error must wrap ErrWakeupAgentNotInvocable, got: %v", ErrWakeupTargetNotOrchestrator)
	}

	// nil service stays false (test/harness compatibility).
	if featureflags.MmxOrchestratorWakeEnabled(context.Background(), nil) {
		t.Fatal("MmxOrchestratorWake must remain false for nil flag service")
	}
	nilSvc := &IssueWakeupService{Tasks: &TaskService{FeatureFlags: nil}}
	if err := nilSvc.mmxWakeupCreatorAllowed(context.Background(), nil, nil, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		t.Fatalf("nil-flag creator guard must be a no-op, got: %v", err)
	}

	// Unset key defaults ON (M-1313).
	defaultFlags := featureflag.NewService(featureflag.NewStaticProvider())
	if !featureflags.MmxOrchestratorWakeEnabled(context.Background(), defaultFlags) {
		t.Fatal("MmxOrchestratorWake must default ON")
	}

	// FF_MMX_ORCHESTRATOR_WAKE=false turns both guards into no-ops.
	t.Setenv("FF_MMX_ORCHESTRATOR_WAKE", "false")
	offFlags := featureflag.NewService(featureflag.NewEnvProvider(featureflag.EnvOverridePrefix))
	offSvc := &IssueWakeupService{Tasks: &TaskService{FeatureFlags: offFlags}}
	if err := offSvc.mmxWakeupCreatorAllowed(context.Background(), nil, nil, pgtype.UUID{}, pgtype.UUID{}, pgtype.UUID{}); err != nil {
		t.Fatalf("kill-switched creator guard must be a no-op, got: %v", err)
	}
	if err := offSvc.mmxWakeupTargetAllowed(context.Background(), nil, nil, pgtype.UUID{}, testUUID(2)); err != nil {
		t.Fatalf("kill-switched target guard must be a no-op, got: %v", err)
	}
}

func TestMmxWakeupTargetAllowedOrchestratorOnly(t *testing.T) {
	wsID := testUUID(10)
	orchestratorID := testUUID(1)
	dbtx := orchestratorCfgDBTX{orchestratorID: orchestratorID}

	flags := featureflag.NewService(featureflag.NewStaticProvider())
	svc := &IssueWakeupService{Tasks: &TaskService{FeatureFlags: flags}}

	if err := svc.mmxWakeupTargetAllowed(context.Background(), dbtx, nil, wsID, orchestratorID); err != nil {
		t.Fatalf("Orchestrator target must be allowed, got: %v", err)
	}

	workers := []struct {
		name string
		id   pgtype.UUID
	}{
		{"Engineer", testUUID(2)},
		{"Freebuff Engineer", testUUID(3)},
		{"Architect", testUUID(4)},
		{"Claude Arc", testUUID(5)},
	}
	for _, w := range workers {
		t.Run(w.name, func(t *testing.T) {
			err := svc.mmxWakeupTargetAllowed(context.Background(), dbtx, nil, wsID, w.id)
			if !errors.Is(err, ErrWakeupTargetNotOrchestrator) {
				t.Fatalf("%s: want ErrWakeupTargetNotOrchestrator, got %v", w.name, err)
			}
		})
	}
}
