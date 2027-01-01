package service

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestResolveAgentRole_PrefersRoleFallsBackToTierRole(t *testing.T) {
	cases := []struct {
		name     string
		role     pgtype.Text
		tierRole pgtype.Text
		want     string
	}{
		{
			name:     "explicit role wins over tier_role",
			role:     pgtype.Text{String: "architect", Valid: true},
			tierRole: pgtype.Text{String: "engineer", Valid: true},
			want:     "architect",
		},
		{
			name:     "role-subtype falls back to tier_role",
			tierRole: pgtype.Text{String: "engineer", Valid: true},
			want:     "engineer",
		},
		{
			name:     "empty role falls back to tier_role",
			role:     pgtype.Text{String: "", Valid: true},
			tierRole: pgtype.Text{String: "reviewer", Valid: true},
			want:     "reviewer",
		},
		{
			name: "neither set resolves empty",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveAgentRole(tc.role, tc.tierRole)
			if got.String != tc.want {
				t.Fatalf("resolveAgentRole(%+v, %+v) = %q, want %q", tc.role, tc.tierRole, got.String, tc.want)
			}
		})
	}
}

func TestScoreMmxCandidate_RoleSubtypeAgentScoresUnderTierRole(t *testing.T) {
	pool := newResolveOriginatorPool(t)
	ctx := context.Background()
	workspaceID, userID, agentID, issueID := seedAttributionFixture(t, pool)
	// CreateRole leaves role NULL and stores the role in tier_role.
	if _, err := pool.Exec(ctx, `UPDATE agent SET subtype = 'role', role = NULL, tier_role = 'engineer' WHERE id = $1`, agentID); err != nil {
		t.Fatalf("mark role-subtype agent: %v", err)
	}
	fx := testutil.New(pool, workspaceID, userID)
	now := time.Now().UTC()
	started := now.Add(-2 * time.Minute)
	completed := now.Add(-time.Minute)
	taskID := fx.Task(t, agentID, testutil.Cols{
		"issue_id":      issueID,
		"status":        "completed",
		"created_at":    started,
		"dispatched_at": started,
		"started_at":    started,
		"completed_at":  completed,
	})
	fx.Cleanup(t, `DELETE FROM mmx_run_score WHERE task_id = $1`, taskID)

	cand := db.ListMmxRunScoreCandidatesRow{
		TaskID:       util.MustParseUUID(taskID),
		IssueID:      util.MustParseUUID(issueID),
		AgentID:      util.MustParseUUID(agentID),
		WorkspaceID:  util.MustParseUUID(workspaceID),
		Status:       "completed",
		CreatedAt:    pgtype.Timestamptz{Time: started, Valid: true},
		DispatchedAt: pgtype.Timestamptz{Time: started, Valid: true},
		StartedAt:    pgtype.Timestamptz{Time: started, Valid: true},
		CompletedAt:  pgtype.Timestamptz{Time: completed, Valid: true},
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := (&MmxRunScoreWorker{}).scoreMmxCandidate(ctx, tx, cand, now); err != nil {
		t.Fatalf("scoreMmxCandidate: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	var got pgtype.Text
	if err := pool.QueryRow(ctx, `SELECT agent_role FROM mmx_run_score WHERE task_id = $1`, taskID).Scan(&got); err != nil {
		t.Fatalf("read score row: %v", err)
	}
	if !got.Valid || got.String != "engineer" {
		t.Fatalf("agent_role = %+v, want %q", got, "engineer")
	}
}
