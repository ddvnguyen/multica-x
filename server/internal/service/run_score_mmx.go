package service

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// MmxScoringVersion is written to mmx_run_score.scoring_version. Bump it when
// the formula changes so rows from different formulas stay distinguishable.
const MmxScoringVersion = 1

// MmxTierBudget is one row of the design §2 tier table.
type MmxTierBudget struct {
	Tier        string
	Number      int
	Weight      float64 // W: cost weight per complexity point
	WorktimeMin float64
	Turns       int
	HandoffsMax int // upper bound of the 0-1 / 1-2 / ≤2 handoff ranges
}

var mmxTierBudgets = map[string]MmxTierBudget{
	"C1": {Tier: "C1", Number: 1, Weight: 1.0, WorktimeMin: 8, Turns: 6, HandoffsMax: 0},
	"C2": {Tier: "C2", Number: 2, Weight: 1.5, WorktimeMin: 20, Turns: 15, HandoffsMax: 1},
	"C3": {Tier: "C3", Number: 3, Weight: 2.5, WorktimeMin: 45, Turns: 30, HandoffsMax: 1},
	"C4": {Tier: "C4", Number: 4, Weight: 4.0, WorktimeMin: 90, Turns: 50, HandoffsMax: 2},
	"C5": {Tier: "C5", Number: 5, Weight: 6.0, WorktimeMin: 150, Turns: 75, HandoffsMax: 2},
}

// MmxTierBudgetFor returns the §2 budget row for a tier string.
func MmxTierBudgetFor(tier string) (MmxTierBudget, bool) {
	b, ok := mmxTierBudgets[tier]
	return b, ok
}

// TaskIntake is the intake record for one issue. ExpectedEffTokens stays nil
// until a (tier, role) cell has enough runs to act as a baseline.
type TaskIntake struct {
	IssueID             string
	ComplexityTier      string // "" = no scope info, so no tier
	ComplexityScore     float64
	ScopeRepos          []string
	ScopeLayer          string
	ScopeACCount        int
	ScopeEstFiles       int
	ExpectedWorktimeMin float64
	ExpectedEffTokens   *int64
	ExpectedTurns       int
	ExpectedHandoffs    int
	Source              string
}

// hasScopeInfo reports whether any scope field was supplied. An empty scope
// yields no tier; it must not be treated as C1.
func hasScopeInfo(layer string, acCount, estFiles int, repos []string) bool {
	return strings.TrimSpace(layer) != "" || acCount > 0 || estFiles > 0 || len(repos) > 0
}

// ComputeIntake derives the tier from scope size (score = AC*1.5 + files*0.5)
// and fills the §2 budgets. Pure, no LLM, no DB.
func ComputeIntake(issueID, layer string, acCount, estFiles int, repos []string) TaskIntake {
	if repos == nil {
		repos = []string{}
	}
	in := TaskIntake{
		IssueID:       issueID,
		ScopeRepos:    repos,
		ScopeLayer:    layer,
		ScopeACCount:  acCount,
		ScopeEstFiles: estFiles,
		Source:        "auto",
	}
	if !hasScopeInfo(layer, acCount, estFiles, repos) {
		return in
	}
	score := float64(acCount)*1.5 + float64(estFiles)*0.5
	in.ComplexityScore = score
	tier := "C5"
	switch {
	case score <= 2:
		tier = "C1"
	case score <= 5:
		tier = "C2"
	case score <= 10:
		tier = "C3"
	case score <= 18:
		tier = "C4"
	}
	return applyTierBudget(in, tier)
}

// IntakeForTier builds a manually chosen intake. Unknown tiers return an
// intake without a tier, which the lock hook then leaves alone.
func IntakeForTier(tier, issueID, layer string, acCount, estFiles int, repos []string) TaskIntake {
	if repos == nil {
		repos = []string{}
	}
	in := TaskIntake{
		IssueID:       issueID,
		ScopeRepos:    repos,
		ScopeLayer:    layer,
		ScopeACCount:  acCount,
		ScopeEstFiles: estFiles,
		Source:        "manual",
	}
	in.ComplexityScore = float64(acCount)*1.5 + float64(estFiles)*0.5
	if _, ok := mmxTierBudgets[tier]; !ok {
		return in
	}
	return applyTierBudget(in, tier)
}

func applyTierBudget(in TaskIntake, tier string) TaskIntake {
	b := mmxTierBudgets[tier]
	in.ComplexityTier = tier
	in.ExpectedWorktimeMin = b.WorktimeMin
	in.ExpectedTurns = b.Turns
	in.ExpectedHandoffs = b.HandoffsMax
	in.ExpectedEffTokens = nil
	return in
}

// EffectiveTokens applies the design §2 weighting:
// input + 4*output + 1.25*cache_write + 0.10*cache_read.
func EffectiveTokens(input, output, cacheRead, cacheWrite int64) int64 {
	v := float64(input) + 4*float64(output) + 1.25*float64(cacheWrite) + 0.10*float64(cacheRead)
	return int64(math.Round(v))
}

// ScoreInput is everything the pure scorer needs. A nil pointer or zero value
// that means "not sourced" removes that component; it never becomes 0.
type ScoreInput struct {
	Tier                string   // C1..C5, "" when no intake
	Outcome             string   // clean_pass|partial_progress|valid_block|no_op|lease_expired|agent_failure|"" (cancelled)
	Infra               bool     // infra failures are excluded from the harness score
	ExpectedWorktimeMin float64  // 0 = unknown
	ActiveWorktimeSec   float64  // 0 = unknown
	ExpectedTurns       int      // 0 = unknown
	TurnsCount          *int     // nil = not sourced
	ExpectedEffTokens   *int64   // nil until the (tier, role) cell has a baseline
	EffectiveTokens     *int64   // nil = not sourced
	ToolErrorRate       *float64 // 0..1, nil = not sourced
	RepeatToolLoops     *int     // nil = not sourced
	ACEvidence          *float64 // 0..1
	CIFirstPass         *bool
	TestsExecuted       *float64 // 0..1
	Identity            *float64 // 0..100
	ModelQuality        *float64 // Q from model_tier.quality; nil = unknown
}

// ScoreOutput mirrors the nullable mmx_run_score columns. Every nil is a
// deliberate "not computable", never a zero.
type ScoreOutput struct {
	Raw      *int
	Expected *int
	Lift     *int
	ModelAdj *int
	Fit      string // "" = unknown
}

var mmxOutcomeScore = map[string]float64{
	"clean_pass":       100,
	"partial_progress": 75,
	"valid_block":      70,
	"no_op":            25,
	"lease_expired":    25,
	"agent_failure":    0,
}

// ScoreRun applies design §3 deterministically. Components that are not
// sourced are dropped and the remaining weights are renormalized.
func ScoreRun(in ScoreInput) ScoreOutput {
	var out ScoreOutput
	// No outcome means no score (cancelled runs), and infra runs are excluded.
	if in.Infra || in.Outcome == "" {
		return out
	}
	raw, ok := rawScore(in)
	if ok {
		r := clampInt(int(math.Round(raw)), 0, 100)
		out.Raw = &r
	}
	budget, hasTier := MmxTierBudgetFor(in.Tier)
	if in.ModelQuality != nil && hasTier {
		e := expectedScore(*in.ModelQuality, budget.Number)
		out.Expected = &e
		if out.Raw != nil {
			lift := *out.Raw - e
			out.Lift = &lift
			adj := clampInt(70+lift, 0, 100)
			out.ModelAdj = &adj
		}
	}
	if in.ModelQuality != nil {
		out.Fit = modelFit(in, out.Raw, *in.ModelQuality, hasTier && in.Tier == "C1")
	}
	return out
}

// expectedScore is E = clamp35..92(72 + 0.65*(Q-65) - 6.0*(C-2)).
func expectedScore(q float64, tierNumber int) int {
	e := 72 + 0.65*(q-65) - 6.0*float64(tierNumber-2)
	return clampInt(int(math.Round(e)), 35, 92)
}

func modelFit(in ScoreInput, raw *int, q float64, isC1 bool) string {
	failing := in.Outcome == "agent_failure" || in.Outcome == "no_op" || in.Outcome == "lease_expired"
	switch {
	case isC1 && q >= 72:
		return "over_provisioned"
	case (in.Tier == "C4" || in.Tier == "C5") && q <= 56 && (failing || (raw != nil && *raw < 50)):
		return "under_provisioned"
	default:
		return "good_fit"
	}
}

// rawScore returns the weighted 0..100 score of the sourced components.
func rawScore(in ScoreInput) (float64, bool) {
	type part struct {
		w float64
		s float64
	}
	var parts []part
	if s, ok := outcomeComponent(in.Outcome); ok {
		parts = append(parts, part{0.40, s})
	}
	if s, ok := verifyComponent(in); ok {
		parts = append(parts, part{0.20, s})
	}
	if s, ok := effComponent(in); ok {
		parts = append(parts, part{0.20, s})
	}
	if in.Identity != nil {
		parts = append(parts, part{0.20, clampFloat(*in.Identity, 0, 100)})
	}
	var wsum, ssum float64
	for _, p := range parts {
		wsum += p.w
		ssum += p.w * p.s
	}
	if wsum == 0 {
		return 0, false
	}
	return ssum / wsum, true
}

func outcomeComponent(outcome string) (float64, bool) {
	s, ok := mmxOutcomeScore[outcome]
	return s, ok
}

// verifyComponent is ac_evidence 50% + ci_first_pass 25% + tests_executed 25%.
func verifyComponent(in ScoreInput) (float64, bool) {
	var wsum, ssum float64
	if in.ACEvidence != nil {
		wsum += 50
		ssum += 50 * clampFloat(*in.ACEvidence*100, 0, 100)
	}
	if in.CIFirstPass != nil {
		wsum += 25
		if *in.CIFirstPass {
			ssum += 25 * 100
		}
	}
	if in.TestsExecuted != nil {
		wsum += 25
		ssum += 25 * clampFloat(*in.TestsExecuted*100, 0, 100)
	}
	if wsum == 0 {
		return 0, false
	}
	return ssum / wsum, true
}

// effComponent is worktime 40% + token 40% + turns 20%, renormalized over
// the sourced parts. Turns carry a penalty for tool errors and repeat loops:
// min(30, 100*tool_error_rate) + 5 per repeat loop (assumed constants).
func effComponent(in ScoreInput) (float64, bool) {
	var wsum, ssum float64
	if in.ExpectedWorktimeMin > 0 && in.ActiveWorktimeSec > 0 {
		activeMin := in.ActiveWorktimeSec / 60
		wsum += 40
		ssum += 40 * 100 * math.Min(1, in.ExpectedWorktimeMin/activeMin)
	}
	if in.ExpectedEffTokens != nil && in.EffectiveTokens != nil && *in.EffectiveTokens > 0 {
		wsum += 40
		ssum += 40 * 100 * math.Min(1, float64(*in.ExpectedEffTokens)/float64(*in.EffectiveTokens))
	}
	if in.ExpectedTurns > 0 && in.TurnsCount != nil && *in.TurnsCount > 0 {
		turns := 100 * math.Min(1, float64(in.ExpectedTurns)/float64(*in.TurnsCount))
		if in.ToolErrorRate != nil {
			turns -= math.Min(30, 100*clampFloat(*in.ToolErrorRate, 0, 1))
		}
		if in.RepeatToolLoops != nil {
			turns -= 5 * float64(*in.RepeatToolLoops)
		}
		wsum += 20
		ssum += 20 * clampFloat(turns, 0, 100)
	}
	if wsum == 0 {
		return 0, false
	}
	return ssum / wsum, true
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	return math.Max(lo, math.Min(hi, v))
}

// MmxGoldenVector is one row of testdata/mmx_run_score_golden.json. A null
// want_* means the value must be NULL.
type MmxGoldenVector struct {
	Name  string          `json:"name"`
	Input ScoreInputJSON  `json:"input"`
	Want  ScoreOutputJSON `json:"want"`
}

// ScoreInputJSON is the JSON shape of ScoreInput used by the golden file.
type ScoreInputJSON struct {
	Tier                string   `json:"tier"`
	Outcome             string   `json:"outcome"`
	Infra               bool     `json:"infra"`
	ExpectedWorktimeMin float64  `json:"expected_worktime_min"`
	ActiveWorktimeSec   float64  `json:"active_worktime_sec"`
	ExpectedTurns       int      `json:"expected_turns"`
	TurnsCount          *int     `json:"turns_count"`
	ToolErrorRate       *float64 `json:"tool_error_rate"`
	RepeatToolLoops     *int     `json:"repeat_tool_loops"`
	ACEvidence          *float64 `json:"ac_evidence"`
	CIFirstPass         *bool    `json:"ci_first_pass"`
	TestsExecuted       *float64 `json:"tests_executed"`
	Identity            *float64 `json:"identity"`
	ModelQuality        *float64 `json:"model_quality"`
}

// ScoreOutputJSON is the JSON shape of the expected ScoreOutput.
type ScoreOutputJSON struct {
	Raw      *int   `json:"raw_score"`
	Expected *int   `json:"expected_score"`
	Lift     *int   `json:"harness_lift"`
	ModelAdj *int   `json:"model_adj_score"`
	Fit      string `json:"model_fit"`
}

// ToScoreInput converts the golden JSON shape into a ScoreInput.
func (j ScoreInputJSON) ToScoreInput() ScoreInput {
	return ScoreInput{
		Tier:                j.Tier,
		Outcome:             j.Outcome,
		Infra:               j.Infra,
		ExpectedWorktimeMin: j.ExpectedWorktimeMin,
		ActiveWorktimeSec:   j.ActiveWorktimeSec,
		ExpectedTurns:       j.ExpectedTurns,
		TurnsCount:          j.TurnsCount,
		ToolErrorRate:       j.ToolErrorRate,
		RepeatToolLoops:     j.RepeatToolLoops,
		ACEvidence:          j.ACEvidence,
		CIFirstPass:         j.CIFirstPass,
		TestsExecuted:       j.TestsExecuted,
		Identity:            j.Identity,
		ModelQuality:        j.ModelQuality,
	}
}

// LoadMmxGoldenVectors reads the JSON golden vectors from path.
func LoadMmxGoldenVectors(path string) ([]MmxGoldenVector, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var vs []MmxGoldenVector
	if err := json.Unmarshal(raw, &vs); err != nil {
		return nil, err
	}
	sort.SliceStable(vs, func(i, j int) bool { return vs[i].Name < vs[j].Name })
	return vs, nil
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
	return clampInt(baseScore+adjustment, 0, 100)
}

// IsMmxRunScoringEnabled is a convenience guard.
func IsMmxRunScoringEnabled(ctx context.Context, flags *featureflag.Service) bool {
	return featureflags.MmxRunScoringEnabled(ctx, flags)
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

// FastPathFor reports whether a run takes the minimal path: infra failures and
// C1 trivial runs. Minimal path still writes the row; infra leaves scores NULL.
func FastPathFor(tier string, infra bool) bool {
	return infra || tier == "C1"
}

// RecomputeMmxRetroAdjustment recomputes the cumulative retro adjustment for
// all run scores on an issue from the mmx_retro_event ledger and writes it
// back (clamped to [-30,+10]). raw_score is never touched.
func RecomputeMmxRetroAdjustment(ctx context.Context, q *db.Queries, issueID pgtype.UUID) error {
	if q == nil || !issueID.Valid {
		return nil
	}
	delta, err := q.GetMmxRetroDeltaByIssue(ctx, issueID)
	if err != nil {
		return err
	}
	adj := RetroAdjust(0, int(delta))
	return q.UpdateMmxRunScoreRetroByIssue(ctx, db.UpdateMmxRunScoreRetroByIssueParams{
		IssueID:          issueID,
		RetroAdjustment:  int32(adj),
	})
}
