package service

import (
	"context"
	"testing"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

func TestMmxRunScoringOffByDefault(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	flags := featureflag.NewService(provider)
	if featureflags.MmxRunScoringEnabled(ctx, flags) {
		t.Fatal("expected mmx_run_scoring off by default")
	}
	svc := &MmxRunScoringService{FeatureFlags: flags}
	if svc.Enabled(ctx) {
		t.Fatal("service should report disabled when flag off")
	}
	// nil flags -> off
	if featureflags.MmxRunScoringEnabled(ctx, nil) {
		t.Fatal("nil flags should resolve to off")
	}
}

func TestMmxRunScoringOnWhenEnabled(t *testing.T) {
	ctx := context.Background()
	provider := featureflag.NewStaticProvider()
	provider.Set(featureflags.MmxRunScoring, featureflag.Rule{Default: true})
	flags := featureflag.NewService(provider)
	if !featureflags.MmxRunScoringEnabled(ctx, flags) {
		t.Fatal("expected on when default true")
	}
	svc := &MmxRunScoringService{FeatureFlags: flags}
	if !svc.Enabled(ctx) {
		t.Fatal("service should report enabled")
	}
}

func TestComputeIntakeDeterministic(t *testing.T) {
	a := ComputeIntake("i1", "backend", 3, 5, []string{"multica-x"})
	b := ComputeIntake("i1", "backend", 3, 5, []string{"multica-x"})
	if a.ComplexityTier != b.ComplexityTier || a.ComplexityScore != b.ComplexityScore {
		t.Fatalf("non-deterministic: %+v vs %+v", a, b)
	}
	if a.ComplexityTier == "" {
		t.Fatal("empty tier")
	}
	if a.ExpectedWorktimeMin <= 0 || a.ExpectedEffTokens <= 0 || a.ExpectedTurns <= 0 {
		t.Fatalf("bad budgets: %+v", a)
	}
}

func TestScoreRunPure(t *testing.T) {
	in := RunScoreInput{ComplexityTier: "C3", ModelQuality: "sonnet-5.6[engineer]", IdentityScore: 80, CIFirstPass: true}
	raw, exp, lift, adj, fit := ScoreRun(in)
	if raw < 0 || raw > 100 {
		t.Fatalf("raw out of range: %d", raw)
	}
	if exp == 0 {
		t.Fatal("expected should be set")
	}
	if lift != raw-exp {
		t.Fatalf("lift mismatch: %d vs %d", lift, raw-exp)
	}
	if adj < 0 || adj > 100 {
		t.Fatalf("adj out of range: %d", adj)
	}
	if fit == "" {
		t.Fatal("empty fit")
	}
}

func TestRetroAdjustClamp(t *testing.T) {
	if v := RetroAdjust(0, 100); v != 10 {
		t.Fatalf("upper clamp: %d", v)
	}
	if v := RetroAdjust(0, -100); v != -30 {
		t.Fatalf("lower clamp: %d", v)
	}
	if v := RetroAdjust(5, -2); v != 3 {
		t.Fatalf("normal: %d", v)
	}
}

func TestFastPath(t *testing.T) {
	if !FastPath(RunScoreInput{InfraFailure: true}) {
		t.Fatal("infra failure should be fast path")
	}
	if !FastPath(RunScoreInput{ComplexityTier: "C1"}) {
		t.Fatal("C1 should be fast path")
	}
	if FastPath(RunScoreInput{ComplexityTier: "C4"}) {
		t.Fatal("C4 should not be fast path")
	}
}
