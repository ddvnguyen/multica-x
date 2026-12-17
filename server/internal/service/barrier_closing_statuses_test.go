package service

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/issuestatus"
)

// childrenWithStatuses builds subIssues the way loadSubIssues does: a
// sub-issue is Closed when the shared barrier predicate says its status closes
// a stage barrier. stageProgress and childrenDone (also used by chat
// children_done conditions) read that Closed flag, so this covers the Go
// mirror end to end for the configured status matrix (M-1007).
func childrenWithStatuses(settings []byte, stageByStatus map[string]int32, statuses ...string) []subIssue {
	children := make([]subIssue, 0, len(statuses))
	for _, status := range statuses {
		category, ok := issuestatus.CategoryForBehavior(status)
		if !ok {
			category = issuestatus.CategoryStarted
		}
		ch := subIssue{
			Closed:  issuestatus.StatusClosesBarrier(settings, status, category, "stage"),
			Backlog: status == issuestatus.Backlog,
		}
		if stage, ok := stageByStatus[status]; ok {
			ch.Stage = pgtype.Int4{Int32: stage, Valid: true}
		}
		children = append(children, ch)
	}
	return children
}

func TestChildrenDoneHonorsBarrierClosingStatuses(t *testing.T) {
	settings := []byte(`{"barrier_closing_statuses":["in_review"]}`)
	unset := []byte(`{}`)

	// Stage 1 in in_review, stage 2 still backlog and waiting for promotion.
	config := childrenWithStatuses(settings, map[string]int32{"in_review": 1, "backlog": 2}, "in_review", "backlog")
	if met, fingerprint, _ := stageProgress(config); !met || fingerprint != "stage:1" {
		t.Fatalf("configured in_review should close stage 1: met=%v fingerprint=%q", met, fingerprint)
	}
	stage := int32(1)
	if met, _, _ := childrenDone(WakeupCondition{Type: "children_done", Stage: &stage}, config); !met {
		t.Fatal("childrenDone(stage 1) should hold when stage 1 sits in a barrier-closing status")
	}

	// Same statuses without the setting keep the default rule.
	plain := childrenWithStatuses(unset, map[string]int32{"in_review": 1, "backlog": 2}, "in_review", "backlog")
	if met, _, _ := stageProgress(plain); met {
		t.Fatal("default workspace: in_review must not close stage 1")
	}
	if met, _, _ := childrenDone(WakeupCondition{Type: "children_done", Stage: &stage}, plain); met {
		t.Fatal("default workspace: childrenDone(stage 1) must not hold on in_review")
	}

	// Baseline terminal statuses still close with no setting at all.
	done := childrenWithStatuses(unset, map[string]int32{"done": 1, "backlog": 2}, "done", "backlog")
	if met, fingerprint, _ := stageProgress(done); !met || fingerprint != "stage:1" {
		t.Fatalf("done should still close stage 1: met=%v fingerprint=%q", met, fingerprint)
	}
	// And the all-children (non-stage) condition uses the same predicate.
	all := childrenWithStatuses(settings, nil, "in_review")
	if met, _, _ := childrenDone(WakeupCondition{Type: "children_done"}, all); !met {
		t.Fatal("childrenDone(all) should hold for a single in_review child when configured")
	}
	if met, _, _ := childrenDone(WakeupCondition{Type: "children_done"}, childrenWithStatuses(unset, nil, "in_review")); met {
		t.Fatal("childrenDone(all) must not hold for in_review by default")
	}
}
