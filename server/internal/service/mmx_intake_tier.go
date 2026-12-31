package service

import (
	"context"
	"fmt"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// ComplexityTierForIssue derives the C1..C5 intake tier from the issue's
// Complexity property. ok is false when the property is unset, so the caller
// leaves the intake alone instead of locking a guessed tier.
func ComplexityTierForIssue(ctx context.Context, database db.DBTX, issue db.Issue) (string, bool) {
	_, complexity, ok := routeDifficulty(ctx, database, issue)
	if !ok || complexity == nil {
		return "", false
	}
	return ComplexityTierFromLevel(int(*complexity)), true
}

// ComplexityTierFromLevel maps a Complexity level (1..10) to its tier:
// 1-2 → C1, 3-4 → C2, 5-6 → C3, 7-8 → C4, 9-10 → C5.
func ComplexityTierFromLevel(level int) string {
	tier := (level + 1) / 2
	if tier < 1 {
		tier = 1
	}
	if tier > 5 {
		tier = 5
	}
	return fmt.Sprintf("C%d", tier)
}
