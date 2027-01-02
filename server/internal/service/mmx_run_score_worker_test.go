package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/testutil"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/protocol"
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

func TestParseMmxInitContext(t *testing.T) {
	t.Run("empty result returns invalid fields", func(t *testing.T) {
		hash, tokens, ok := parseMmxInitContext(nil)
		if hash.Valid || tokens.Valid || ok.Valid {
			t.Fatalf("expected invalid fields for nil result, got hash=%+v tokens=%+v ok=%+v", hash, tokens, ok)
		}
	})

	t.Run("missing init_context returns invalid fields", func(t *testing.T) {
		hash, tokens, ok := parseMmxInitContext([]byte(`{"session_start_reason":"fresh"}`))
		if hash.Valid || tokens.Valid || ok.Valid {
			t.Fatalf("expected invalid fields when init_context absent, got hash=%+v tokens=%+v ok=%+v", hash, tokens, ok)
		}
	})

	t.Run("valid init_context extracts hash tokens and in_band", func(t *testing.T) {
		raw := []byte(`{"init_context":{"prefix_sha256":"abc123","total_tokens":12400,"in_band":true}}`)
		hash, tokens, ok := parseMmxInitContext(raw)
		if !hash.Valid || hash.String != "abc123" {
			t.Fatalf("hash = %+v, want abc123", hash)
		}
		if !tokens.Valid || tokens.Int64 != 12400 {
			t.Fatalf("tokens = %+v, want 12400", tokens)
		}
		if !ok.Valid || !ok.Bool {
			t.Fatalf("in_band = %+v, want true", ok)
		}
	})

	t.Run("zero tokens and false in_band remain valid", func(t *testing.T) {
		raw := []byte(`{"init_context":{"prefix_sha256":"def456","total_tokens":0,"in_band":false}}`)
		hash, tokens, ok := parseMmxInitContext(raw)
		if !hash.Valid || hash.String != "def456" {
			t.Fatalf("hash = %+v, want def456", hash)
		}
		if !tokens.Valid || tokens.Int64 != 0 {
			t.Fatalf("tokens = %+v, want 0", tokens)
		}
		if !ok.Valid || ok.Bool {
			t.Fatalf("in_band = %+v, want false", ok)
		}
	})
}

func TestBuildTaskFailResult(t *testing.T) {
	t.Run("empty request returns nil", func(t *testing.T) {
		if got := buildTaskFailResult(protocol.TaskFailRequest{Error: "boom"}); got != nil {
			t.Fatalf("expected nil result, got %s", string(got))
		}
	})

	t.Run("populates sanitized session metadata and init_context", func(t *testing.T) {
		got := buildTaskFailResult(protocol.TaskFailRequest{
			Error:              "boom",
			SessionStart:       "cold\x00",
			SessionStartReason: "fresh\x00",
			Model:              "gemini-helium\x00",
			LastContextTokens:  42000,
			InitContext:        json.RawMessage(`{"prefix_sha256":"sha\u0000x","total_tokens":8192,"in_band":true}`),
		})
		if got == nil {
			t.Fatal("expected non-nil result")
		}
		var m map[string]any
		if err := json.Unmarshal(got, &m); err != nil {
			t.Fatalf("unmarshal result: %v", err)
		}
		if m["session_start"] != "cold" {
			t.Fatalf("session_start = %v, want cold", m["session_start"])
		}
		if m["session_start_reason"] != "fresh" {
			t.Fatalf("session_start_reason = %v, want fresh", m["session_start_reason"])
		}
		if m["model"] != "gemini-helium" {
			t.Fatalf("model = %v, want gemini-helium", m["model"])
		}
		if m["last_context_tokens"] != float64(42000) {
			t.Fatalf("last_context_tokens = %v, want 42000", m["last_context_tokens"])
		}
		ic, ok := m["init_context"].(map[string]any)
		if !ok {
			t.Fatalf("init_context = %T, want object", m["init_context"])
		}
		if ic["prefix_sha256"] != "shax" {
			t.Fatalf("prefix_sha256 = %v, want shax", ic["prefix_sha256"])
		}
	})

	t.Run("drops invalid init_context json", func(t *testing.T) {
		got := buildTaskFailResult(protocol.TaskFailRequest{
			Error:       "boom",
			InitContext: json.RawMessage(`{invalid`),
		})
		if got != nil {
			t.Fatalf("expected nil result for invalid init_context only, got %s", string(got))
		}
	})
}
