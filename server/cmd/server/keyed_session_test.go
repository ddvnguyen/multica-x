package main

// M-1009: GetLastTaskSession keyed by runtime (hard filter) and model
// (preference only). Same DB harness as rerun_session_test.go: skips when
// testPool is nil (no DATABASE_URL / unreachable DB), so it needs CI or a
// migrated local Postgres to actually exercise the SQL.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func insertKeyedTerminalTask(t *testing.T, agentID, runtimeID, issueID, sessionID, model string, ageMinutes int) {
	t.Helper()
	if _, err := testPool.Exec(context.Background(), `
		INSERT INTO agent_task_queue (agent_id, runtime_id, issue_id, status, priority, started_at, completed_at, session_id, work_dir, model_override)
		VALUES ($1, $2, $3, 'completed', 0, now() - ($4 * interval '1 minute') - interval '30 seconds', now() - ($4 * interval '1 minute'), $5, '/tmp/keyed', $6)
	`, agentID, runtimeID, issueID, ageMinutes, sessionID, model); err != nil {
		t.Fatalf("insert keyed terminal task %s: %v", sessionID, err)
	}
}

func keyedLastTaskSession(t *testing.T, queries *db.Queries, agentID, issueID string, runtimeID pgtype.UUID, model pgtype.Text) db.GetLastTaskSessionRow {
	t.Helper()
	prior, err := queries.GetLastTaskSession(context.Background(), db.GetLastTaskSessionParams{
		AgentID:   pgtype.UUID{Bytes: parseUUIDBytes(agentID), Valid: true},
		IssueID:   pgtype.UUID{Bytes: parseUUIDBytes(issueID), Valid: true},
		RuntimeID: runtimeID,
		Model:     model,
	})
	if err != nil {
		t.Fatalf("GetLastTaskSession failed: %v", err)
	}
	if !prior.SessionID.Valid || prior.SessionID.String == "" {
		t.Fatal("expected a session, got none")
	}
	return prior
}

// A session recorded on another runtime must never resume on this claim, even
// when it is the newest terminal row on the issue.
func TestGetLastTaskSessionRuntimeHardFilter(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}

	issueID, agentID, runtimeA := setupRerunTestFixture(t)
	t.Cleanup(func() { cleanupRerunFixture(t, issueID) })

	ctx := context.Background()
	var runtimeB string
	if err := testPool.QueryRow(ctx, `
		INSERT INTO agent_runtime (
			workspace_id, daemon_id, name, runtime_mode, provider, status, device_info, metadata, last_seen_at
		)
		VALUES ($1, NULL, 'Keyed session runtime B', 'local', 'm1009_keyed_session', 'online', '{}'::jsonb, '{}'::jsonb, now())
		RETURNING id::text
	`, parseUUID(testWorkspaceID)).Scan(&runtimeB); err != nil {
		t.Fatalf("create runtime B: %v", err)
	}
	t.Cleanup(func() {
		_, _ = testPool.Exec(context.Background(), `DELETE FROM agent_runtime WHERE id = $1`, runtimeB)
	})

	insertKeyedTerminalTask(t, agentID, runtimeA, issueID, "keyed-runtime-a", "model-a", 10)
	insertKeyedTerminalTask(t, agentID, runtimeB, issueID, "keyed-runtime-b", "model-b", 5)

	queries := db.New(testPool)
	runtimeAUUID := pgtype.UUID{Bytes: parseUUIDBytes(runtimeA), Valid: true}

	// Keyed to runtime A: the older session there wins over the newer one
	// recorded on runtime B.
	if prior := keyedLastTaskSession(t, queries, agentID, issueID, runtimeAUUID, pgtype.Text{}); prior.SessionID.String != "keyed-runtime-a" {
		t.Fatalf("runtime-keyed lookup = %q, want keyed-runtime-a", prior.SessionID.String)
	}
	// Unkeyed: plain newest-first, exactly the pre-M-1009 behaviour.
	if prior := keyedLastTaskSession(t, queries, agentID, issueID, pgtype.UUID{}, pgtype.Text{}); prior.SessionID.String != "keyed-runtime-b" {
		t.Fatalf("unkeyed lookup = %q, want keyed-runtime-b", prior.SessionID.String)
	}
}

// The model key is a preference: a matching older session beats a newer
// non-matching one, a miss (or no model at all) keeps newest-first.
func TestGetLastTaskSessionModelPreference(t *testing.T) {
	if testPool == nil {
		t.Skip("no database connection")
	}

	issueID, agentID, runtimeID := setupRerunTestFixture(t)
	t.Cleanup(func() { cleanupRerunFixture(t, issueID) })

	insertKeyedTerminalTask(t, agentID, runtimeID, issueID, "keyed-model-a", "model-a", 10)
	insertKeyedTerminalTask(t, agentID, runtimeID, issueID, "keyed-model-b", "model-b", 5)

	queries := db.New(testPool)
	runtimeUUID := pgtype.UUID{Bytes: parseUUIDBytes(runtimeID), Valid: true}
	modelText := func(s string) pgtype.Text { return pgtype.Text{String: s, Valid: true} }

	if prior := keyedLastTaskSession(t, queries, agentID, issueID, runtimeUUID, modelText("model-a")); prior.SessionID.String != "keyed-model-a" {
		t.Fatalf("model-a preference = %q, want keyed-model-a", prior.SessionID.String)
	}
	// Match is case-insensitive (lower() on both sides).
	if prior := keyedLastTaskSession(t, queries, agentID, issueID, runtimeUUID, modelText("MODEL-A")); prior.SessionID.String != "keyed-model-a" {
		t.Fatalf("MODEL-A preference = %q, want keyed-model-a", prior.SessionID.String)
	}
	// No model key: newest eligible session, unchanged.
	if prior := keyedLastTaskSession(t, queries, agentID, issueID, runtimeUUID, pgtype.Text{}); prior.SessionID.String != "keyed-model-b" {
		t.Fatalf("no-model lookup = %q, want keyed-model-b", prior.SessionID.String)
	}
	// Preference miss: still the newest, never an exclusion.
	if prior := keyedLastTaskSession(t, queries, agentID, issueID, runtimeUUID, modelText("no-such-model")); prior.SessionID.String != "keyed-model-b" {
		t.Fatalf("model-miss lookup = %q, want keyed-model-b", prior.SessionID.String)
	}
}
