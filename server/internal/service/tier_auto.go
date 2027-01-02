package service

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-1330: min_difficulty = 0 (Auto) derives a tier's effective difficulty
// floor from its quality score and cost band. The same pure function backs
// both the resolver (Auto gating) and the API suggestion badge, so
// "Auto" and "Recommended" can never disagree.

const (
	// tierEmpiricalMinRuns is the sample count below which a tier's stored
	// quality is trusted unchanged (M-1283).
	tierEmpiricalMinRuns = 5
	// tierEmpiricalWindow bounds the empirical sample to recent runs.
	tierEmpiricalWindow = 30 * 24 * time.Hour
	// model_adj_score is centered on 70 (70 + raw - expected); the empirical
	// signal moves stored quality by at most ±10 points.
	tierEmpiricalBaseline = 70.0
	tierEmpiricalMaxLift  = 10.0
)

// TierEmpiricalQuality is one tier's empirical run-score rollup.
type TierEmpiricalQuality struct {
	AvgModelAdjScore float64
	Runs             int
}

// ListTierEmpiricalQualities loads per-tier empirical quality rollups for a
// workspace. Failures degrade to an empty map: Auto falls back to stored
// quality, never fails a resolve or a list request.
func ListTierEmpiricalQualities(ctx context.Context, q *db.Queries, workspaceID pgtype.UUID, now time.Time) map[string]TierEmpiricalQuality {
	out := map[string]TierEmpiricalQuality{}
	if q == nil {
		return out
	}
	rows, err := q.ListTierEmpiricalQuality(ctx, db.ListTierEmpiricalQualityParams{
		WorkspaceID: workspaceID,
		CreatedAt:   pgtype.Timestamptz{Time: now.Add(-tierEmpiricalWindow), Valid: true},
	})
	if err != nil {
		return out
	}
	for _, row := range rows {
		if !row.TierID.Valid {
			continue
		}
		out[util.UUIDToString(row.TierID)] = TierEmpiricalQuality{
			AvgModelAdjScore: row.AvgModelAdjScore,
			Runs:             int(row.Runs),
		}
	}
	return out
}

// tierEmpiricalBlendedQuality is stored quality adjusted by the empirical
// signal once there are enough samples: Q + clamp(avg(adj) - 70, -10, +10).
// model_adj_score is already quality-scale relative to the expected score, so
// it shifts Q instead of replacing it.
func tierEmpiricalBlendedQuality(t db.ModelTier, emp TierEmpiricalQuality) int {
	quality := tierEffectiveQuality(t)
	if emp.Runs < tierEmpiricalMinRuns {
		return quality
	}
	lift := emp.AvgModelAdjScore - tierEmpiricalBaseline
	if lift > tierEmpiricalMaxLift {
		lift = tierEmpiricalMaxLift
	}
	if lift < -tierEmpiricalMaxLift {
		lift = -tierEmpiricalMaxLift
	}
	blended := int(math.Round(float64(quality) + lift))
	if blended < 0 {
		return 0
	}
	if blended > 100 {
		return 100
	}
	return blended
}

// tierQualityMinDifficulty maps the M-888 quality bands to a difficulty floor.
func tierQualityMinDifficulty(quality int) int {
	switch {
	case quality >= 70:
		return 5
	case quality >= 62:
		return 4
	case quality >= 55:
		return 3
	case quality >= 45:
		return 2
	default:
		return 1
	}
}

// tierIsFreeOrLocal reports whether a tier is Band 3: free quota, a local
// quota kind, local_power, or explicitly cost 0. NULL cost is unknown, not free.
func tierIsFreeOrLocal(t db.ModelTier) bool {
	if t.IsFree {
		return true
	}
	if t.Cost.Valid {
		if f, err := t.Cost.Float64Value(); err == nil && f.Valid && f.Float64 == 0 {
			return true
		}
	}
	if CostModelFromTier(t.CostModel) == CostModelLocalPower {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(t.QuotaKind), "local") {
		return true
	}
	for _, kind := range t.QuotaKinds {
		if strings.EqualFold(strings.TrimSpace(kind), "local") {
			return true
		}
	}
	return false
}

// tierAutoFloorBand clamps the quality floor to the tier's cost band:
// Band 3 free/local [1,2], Band 1 frontier (paid & quality >= 70) [4,5],
// Band 2 paid [3,4].
func tierAutoFloorBand(t db.ModelTier, quality int) (int, int) {
	if tierIsFreeOrLocal(t) {
		return 1, 2
	}
	if quality >= 70 {
		return 4, 5
	}
	return 3, 4
}

// TierSuggestedMinDifficulty is the single Auto-floor function shared by the
// resolver and the API suggestion badge. It returns 1..5.
func TierSuggestedMinDifficulty(t db.ModelTier, emp TierEmpiricalQuality) int {
	quality := tierEmpiricalBlendedQuality(t, emp)
	floor := tierQualityMinDifficulty(quality)
	lo, hi := tierAutoFloorBand(t, quality)
	if floor < lo {
		floor = lo
	}
	if floor > hi {
		floor = hi
	}
	return floor
}

// TierEmpiricalDisplayQuality returns the blended empirical quality when the
// tier has enough samples to move it, and false otherwise.
func TierEmpiricalDisplayQuality(t db.ModelTier, emp TierEmpiricalQuality) (int, bool) {
	if emp.Runs < tierEmpiricalMinRuns {
		return 0, false
	}
	return tierEmpiricalBlendedQuality(t, emp), true
}

func (s *TaskService) tierEmpiricalLookup(ctx context.Context, workspaceID pgtype.UUID) map[string]TierEmpiricalQuality {
	if s == nil || s.Queries == nil {
		return nil
	}
	return ListTierEmpiricalQualities(ctx, s.Queries, workspaceID, time.Now())
}

func tierAutoFloorFunc(empirical map[string]TierEmpiricalQuality) func(db.ModelTier) int {
	return func(t db.ModelTier) int {
		return TierSuggestedMinDifficulty(t, empirical[util.UUIDToString(t.ID)])
	}
}

// gateTiersByMinDifficulty splits candidates by the difficulty gate (M-888,
// M-1330). An explicit 1..5 min_difficulty is a hard gate: tiers above this
// task's difficulty are dropped. Auto (0) is never a hard gate: a tier whose
// auto floor is above this task is deferred to the eligible pool, so the
// resolver tries it after the primary qualifying set instead of failing the
// resolve (e.g. an all-frontier list on a routine task).
func gateTiersByMinDifficulty(tiers []db.ModelTier, difficulty int, minDiffOf func(db.ModelTier) int, autoFloorOf func(db.ModelTier) int) (eligible, deferred []db.ModelTier) {
	eligible = make([]db.ModelTier, 0, len(tiers))
	deferred = make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		min := minDiffOf(t)
		if min > 0 {
			if difficulty < min {
				continue
			}
			eligible = append(eligible, t)
			continue
		}
		if autoFloorOf != nil && difficulty < autoFloorOf(t) {
			deferred = append(deferred, t)
			continue
		}
		eligible = append(eligible, t)
	}
	return eligible, deferred
}

// concatTiers returns eligible followed by deferred as one slice without
// aliasing the inputs.
func concatTiers(eligible, deferred []db.ModelTier) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(eligible)+len(deferred))
	out = append(out, eligible...)
	out = append(out, deferred...)
	return out
}

// keepTiersInSet filters tiers to those present in allowed.
func keepTiersInSet(tiers []db.ModelTier, allowed map[string]struct{}) []db.ModelTier {
	out := make([]db.ModelTier, 0, len(tiers))
	for _, t := range tiers {
		if _, ok := allowed[util.UUIDToString(t.ID)]; ok {
			out = append(out, t)
		}
	}
	return out
}

func tierSet(tiers []db.ModelTier) map[string]struct{} {
	out := make(map[string]struct{}, len(tiers))
	for _, t := range tiers {
		out[util.UUIDToString(t.ID)] = struct{}{}
	}
	return out
}
