package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// TestGetLastTaskSession_ThreadScope pins that the thread filter chooses which
// sessions belong to a thread, but never which run of a session is newest.
func TestGetLastTaskSession_ThreadScope(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agentID, runtimeID := mul8188Agent(t)
	issueID := dbfx.Issue(t, "thread scoped session lookup")
	threadA := dbfx.Comment(t, issueID, "thread a")
	threadB := dbfx.Comment(t, issueID, "thread b")

	run := func(session, trigger, status, reason, age string) {
		cols := testutil.Cols{
			"runtime_id":   runtimeID,
			"issue_id":     issueID,
			"status":       status,
			"session_id":   session,
			"started_at":   testutil.Raw("now() - interval '" + age + "'"),
			"completed_at": testutil.Raw("now() - interval '" + age + "'"),
		}
		if trigger != "" {
			cols["trigger_comment_id"] = trigger
		}
		if reason != "" {
			cols["failure_reason"] = reason
		}
		dbfx.Task(t, agentID, cols)
	}
	lookup := func(thread string) string {
		t.Helper()
		params := db.GetLastTaskSessionParams{AgentID: parseUUID(agentID), IssueID: parseUUID(issueID)}
		if thread != "" {
			params.CommentThreadID = parseUUID(thread)
		}
		got, err := testHandler.Queries.GetLastTaskSession(context.Background(), params)
		if errors.Is(err, pgx.ErrNoRows) {
			return ""
		}
		if err != nil {
			t.Fatalf("GetLastTaskSession: %v", err)
		}
		return got.SessionID.String
	}

	run("sess-a", threadA, "completed", "", "3 hours")
	run("sess-b", threadB, "completed", "", "2 hours")
	if got := lookup(threadA); got != "sess-a" {
		t.Fatalf("thread a session = %q, want sess-a", got)
	}
	if got := lookup(""); got != "sess-b" {
		t.Fatalf("issue session = %q, want sess-b", got)
	}

	// A run with no comment poisons thread a's session: the thread must not
	// fall back to that session's older healthy row.
	run("sess-a", "", "failed", "api_invalid_request", "1 hour")
	if got := lookup(threadA); got != "" {
		t.Fatalf("thread a session = %q, want none after the session was poisoned", got)
	}
	if got := lookup(threadB); got != "sess-b" {
		t.Fatalf("thread b session = %q, want sess-b", got)
	}
}
