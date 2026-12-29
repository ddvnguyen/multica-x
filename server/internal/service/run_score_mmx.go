package service

import (
	"context"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// RunScoreInput is the single completion-flush payload shipped by the daemon
// (and/or derived server-side) for one finished run. Accumulated in memory
// during the run and flushed once at completion.
type RunScoreInput struct {
	TaskID          string
	IssueID         string
	WorkspaceID     string
	AgentID         string
	AgentRole       string
	RuntimeID       string
	TierID          string
	ModelID         string
	ModelQuality    string
	ModelQualityNum float64 // numeric Q_m from model_tier.quality; 0 means unknown
	WarmSession     bool
	ComplexityTier  string

	QueueWaitSec         float64
	WallClockSec         float64
	ActiveWorktimeSec    float64
	TimeToFirstOutputSec float64
	WorktimeRatio        float64
	LeaseExtensions      int

	InputTokens       int64
	OutputTokens      int64
	CacheReadTokens   int64
	CacheWriteTokens  int64
	EffectiveTokens   int64
	CostUSDEst        float64
	CostModel         string
	InitContextTokens int64
	InitBudgetOK      bool
	ContextPeakPct    float64

	TurnsCount      int
	StepsCount      int
	CompactionCount int
	SubagentSpawns  int

	ToolsUsedJSON   string
	MCPServersUsed  []string
	TotalToolCalls  int
	ToolErrorCount  int
	ToolErrorRate   float64
	RepeatToolLoops int

	SkillsInjected int
	SkillsLoaded   int

	IdentityBehaviorJSON string
	IdentityScore        int

	OutcomeClass       string
	InfraFailure       bool
	CIFirstPass        bool
	ACEvidenceRatio    float64
	TestsExecutedRatio float64
	HandoffsCount      int
	RetroAdjustment    int

	// Trivial fast-path hint.
	FastPath bool
}

// TaskIntake is the locked intake record computed on issue -> in_progress.
type TaskIntake struct {
	IssueID             string
	ComplexityTier      string
	ComplexityScore     float64
	ScopeRepos          []string
	ScopeLayer          string
	ScopeACCount        int
	ScopeEstFiles       int
	ExpectedWorktimeMin float64
	ExpectedEffTokens   int64
	ExpectedTurns       int
	ExpectedHandoffs    int
	LockedAt            string
	Source              string
}

// ComputeIntake deterministically derives scope/complexity/expected budgets
// from issue text + AC count + est files. Pure, no LLM, no DB.
func ComputeIntake(issueID, layer string, acCount, estFiles int, repos []string) TaskIntake {
	score := float64(acCount)*1.5 + float64(estFiles)*0.5
	tier := "C3"
	switch {
	case score <= 2:
		tier = "C1"
	case score <= 5:
		tier = "C2"
	case score <= 10:
		tier = "C3"
	case score <= 18:
		tier = "C4"
	default:
		tier = "C5"
	}
	// Expected budgets per tier rubric (rough).
	turns := 4
	handoffs := 0
	worktime := 15.0
	effTokens := int64(4000)
	switch tier {
	case "C1":
		turns, handoffs, worktime, effTokens = 2, 0, 5, 1500
	case "C2":
		turns, handoffs, worktime, effTokens = 3, 0, 10, 3000
	case "C3":
		turns, handoffs, worktime, effTokens = 6, 1, 20, 8000
	case "C4":
		turns, handoffs, worktime, effTokens = 10, 2, 40, 16000
	case "C5":
		turns, handoffs, worktime, effTokens = 16, 3, 60, 32000
	}
	return TaskIntake{
		IssueID:             issueID,
		ComplexityTier:      tier,
		ComplexityScore:     score,
		ScopeRepos:          repos,
		ScopeLayer:          layer,
		ScopeACCount:        acCount,
		ScopeEstFiles:       estFiles,
		ExpectedWorktimeMin: worktime,
		ExpectedEffTokens:   effTokens,
		ExpectedTurns:       turns,
		ExpectedHandoffs:    handoffs,
		Source:              "auto",
	}
}

// ScoreRun computes raw_score, expected_score, harness_lift, model_adj_score,
// model_fit deterministically from a RunScoreInput. Pure Go, no LLM.
func ScoreRun(in RunScoreInput) (raw, expected, lift, modelAdj int, fit string) {
	// Expected score prior by complexity tier.
	expectedByTier := map[string]int{"C1": 80, "C2": 75, "C3": 70, "C4": 65, "C5": 60}
	exp, ok := expectedByTier[in.ComplexityTier]
	if !ok {
		exp = 0
	}
	expected = exp

	// Raw score components (0-100).
	score := 70
	// worktime ratio penalty/bonus
	if in.WorktimeRatio > 0 && in.WorktimeRatio < 2 {
		score += 5
	}
	if in.ToolErrorRate > 0.2 {
		score -= 10
	}
	if in.InfraFailure {
		score -= 20
	}
	if in.CIFirstPass {
		score += 5
	}
	if in.IdentityScore > 0 {
		score += (in.IdentityScore - 70) / 5
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	raw = score

	// retro adjustment capped [-30,+10] applied by caller; here just clamp raw.
	if expected == 0 {
		lift = 0
		modelAdj = raw
	} else {
		lift = raw - expected
		modelAdj = 70 + lift
	}
	if modelAdj < 0 {
		modelAdj = 0
	}
	if modelAdj > 100 {
		modelAdj = 100
	}

	// model fit
	fit = "good_fit"
	q := in.ModelQualityNum
	if q <= 0 {
		// unknown quality: do not guess fit
		fit = "unknown"
	} else {
		if raw >= 85 && q < 60 {
			fit = "over_provisioned"
		} else if raw < 60 && q >= 75 {
			fit = "under_provisioned"
		} else {
			fit = "good_fit"
		}
	}
	return
}

// RetroAdjust clamps a retro delta into [-30,+10].
func RetroAdjust(current, delta int) int {
	v := current + delta
	if v < -30 {
		v = -30
	}
	if v > 10 {
		v = 10
	}
	return v
}

// RetroApply keeps the base (raw) score separate from the retro adjustment:
// the base is never mutated by retro; the final is base + clamped adjustment.
// adjustment must already be clamped via RetroAdjust before calling.
func RetroApply(baseScore, adjustment int) int {
	v := baseScore + adjustment
	if v < 0 {
		v = 0
	}
	if v > 100 {
		v = 100
	}
	return v
}

// IsMmxRunScoringEnabled is a convenience guard.
func IsMmxRunScoringEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return featureflags.MmxRunScoringEnabled(ctx, flags)
}

// IntakeForTier builds a TaskIntake for an explicitly given tier, using the
// tier rubric budgets and the provided scope fields. Pure Go, no LLM.
func IntakeForTier(tier, issueID, layer string, acCount, estFiles int, repos []string) TaskIntake {
	turns, handoffs, worktime, effTokens := 6, 1, 20.0, int64(8000)
	switch tier {
	case "C1":
		turns, handoffs, worktime, effTokens = 2, 0, 5, 1500
	case "C2":
		turns, handoffs, worktime, effTokens = 3, 0, 10, 3000
	case "C3":
		turns, handoffs, worktime, effTokens = 6, 1, 20, 8000
	case "C4":
		turns, handoffs, worktime, effTokens = 10, 2, 40, 16000
	case "C5":
		turns, handoffs, worktime, effTokens = 16, 3, 60, 32000
	}
	score := float64(acCount)*1.5 + float64(estFiles)*0.5
	if repos == nil {
		repos = []string{}
	}
	return TaskIntake{
		IssueID:             issueID,
		ComplexityTier:      tier,
		ComplexityScore:     score,
		ScopeRepos:          repos,
		ScopeLayer:          layer,
		ScopeACCount:        acCount,
		ScopeEstFiles:       estFiles,
		ExpectedWorktimeMin: worktime,
		ExpectedEffTokens:   effTokens,
		ExpectedTurns:       turns,
		ExpectedHandoffs:    handoffs,
		Source:              "manual",
	}
}

// MmxRunScoringService is the fork-only service holder. DB writes are
// performed by the batch worker; this struct holds the feature flag + deps.
type MmxRunScoringService struct {
	FeatureFlags *featureflag.Service
}

// Enabled reports whether the surface is on.
func (s *MmxRunScoringService) Enabled(ctx context.Context) bool {
	if s == nil {
		return false
	}
	return featureflags.MmxRunScoringEnabled(ctx, s.FeatureFlags)
}

// FastPath reports whether a run qualifies for the trivial-input fast path.
func FastPath(in RunScoreInput) bool {
	if in.FastPath {
		return true
	}
	if in.InfraFailure {
		return true
	}
	if in.ComplexityTier == "C1" {
		return true
	}
	return false
}
