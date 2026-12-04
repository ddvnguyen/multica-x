package handler

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// threadScopeFixture is an issue with an agent, a runtime and two comment
// threads to hang runs off (S3/M-669).
type threadScopeFixture struct {
	agentID   string
	runtimeID string
	issueID   string
	threadOne string
	threadTwo string
}

func newThreadScopeFixture(t *testing.T, name string) threadScopeFixture {
	t.Helper()
	runtimeID := dbfx.Runtime(t, "thread-scope-runtime-"+name)
	agentID := dbfx.Agent(t, "thread-scope-agent-"+name, runtimeID)
	issueID := dbfx.Issue(t, "thread scope "+name, testutil.Cols{
		"assignee_type": "agent",
		"assignee_id":   agentID,
	})
	return threadScopeFixture{
		agentID:   agentID,
		runtimeID: runtimeID,
		issueID:   issueID,
		threadOne: dbfx.Comment(t, issueID, "thread one"),
		threadTwo: dbfx.Comment(t, issueID, "thread two"),
	}
}

// run records one terminal run of sessionID, optionally inside a comment
// thread (NULL comment_thread_id models a trigger that is not a comment: an
// assignment, a rerun, a sweep).
func (f threadScopeFixture) run(t *testing.T, sessionID, threadID, status string, cols testutil.Cols) string {
	t.Helper()
	over := testutil.Cols{
		"issue_id":   f.issueID,
		"runtime_id": f.runtimeID,
		"session_id": sessionID,
		"work_dir":   "/work/" + sessionID,
		"status":     status,
	}
	if threadID != "" {
		// The 451 trigger derives comment_thread_id from the trigger comment
		// (set_agent_task_comment_thread), so this is how a real row gets a
		// thread scope; writing the column directly would be overwritten.
		over["trigger_comment_id"] = threadID
	}
	for k, v := range cols {
		over[k] = v
	}
	return dbfx.Task(t, f.agentID, over)
}

func (f threadScopeFixture) lookup(t *testing.T, threadID string) (db.GetLastTaskSessionRow, error) {
	t.Helper()
	params := db.GetLastTaskSessionParams{
		AgentID: parseUUID(f.agentID),
		IssueID: parseUUID(f.issueID),
	}
	if threadID != "" {
		params.CommentThreadID = parseUUID(threadID)
	}
	return testHandler.Queries.GetLastTaskSession(context.Background(), params)
}

// at returns a terminal timestamp expression relative to now.
func at(interval string) testutil.Raw { return testutil.Raw(interval) }

// TestGetLastTaskSessionThreadFilterIsolatesThreads pins the thread scope: a
// thread resumes the session that belongs to it, not whichever session is the
// newest on the issue, and a thread that never ran gets no candidate at all
// (which is what lets the server resolve a warm parent to FORK instead of
// resuming another thread's conversation).
func TestGetLastTaskSessionThreadFilterIsolatesThreads(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	f := newThreadScopeFixture(t, "isolates")
	f.run(t, "sess-one", f.threadOne, "completed", testutil.Cols{
		"started_at":   at("now() - interval '20 minutes'"),
		"completed_at": at("now() - interval '20 minutes'"),
	})
	f.run(t, "sess-two", f.threadTwo, "completed", testutil.Cols{
		"started_at":   at("now() - interval '2 minutes'"),
		"completed_at": at("now() - interval '2 minutes'"),
	})

	one, err := f.lookup(t, f.threadOne)
	if err != nil {
		t.Fatalf("thread one lookup: %v", err)
	}
	if one.SessionID.String != "sess-one" {
		t.Fatalf("thread one resumed %q, want sess-one", one.SessionID.String)
	}

	two, err := f.lookup(t, f.threadTwo)
	if err != nil {
		t.Fatalf("thread two lookup: %v", err)
	}
	if two.SessionID.String != "sess-two" {
		t.Fatalf("thread two resumed %q, want sess-two", two.SessionID.String)
	}

	// The issue-level lookup (NULL filter, the fork-parent resolution) keeps
	// its pre-S3 meaning: the newest session anywhere on the issue.
	issue, err := f.lookup(t, "")
	if err != nil {
		t.Fatalf("issue lookup: %v", err)
	}
	if issue.SessionID.String != "sess-two" {
		t.Fatalf("issue lookup resumed %q, want the newest sess-two", issue.SessionID.String)
	}

	// A thread with no run has nothing to resume and must not borrow another
	// thread's session.
	empty := dbfx.Comment(t, f.issueID, "never ran")
	if row, err := f.lookup(t, empty); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a thread that never ran returned %q (err %v), want no row", row.SessionID.String, err)
	}
}

// TestGetLastTaskSessionThreadFilterDoesNotRevivePoisonedSession is the
// cross-trigger half of the thread scope. Session S completed in thread one,
// then a NON-comment trigger (comment_thread_id NULL) resumed S and poisoned
// it. Judging S by its latest row is what keeps it out; narrowing the
// per-session reduction to the thread instead would return the older healthy
// thread-one row and resurrect the dead session — the wormhole GH #5975 closed,
// reopened by the thread filter. Both lookups must see the poison: the thread
// one, and the issue-level one the fork-parent resolution uses.
func TestGetLastTaskSessionThreadFilterDoesNotRevivePoisonedSession(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	f := newThreadScopeFixture(t, "poisoned")
	f.run(t, "sess-shared", f.threadOne, "completed", testutil.Cols{
		"started_at":   at("now() - interval '20 minutes'"),
		"completed_at": at("now() - interval '20 minutes'"),
	})
	// The poisoned resume, recorded outside any comment thread.
	f.run(t, "sess-shared", "", "failed", testutil.Cols{
		"started_at":   at("now() - interval '5 minutes'"),
		"completed_at": at("now() - interval '5 minutes'"),
		"error":        "provider rejected the request: invalid conversation history received",
	})

	for _, tc := range []struct {
		name   string
		thread string
	}{
		{name: "thread one", thread: f.threadOne},
		{name: "issue level", thread: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row, err := f.lookup(t, tc.thread)
			if err == nil {
				t.Fatalf("poisoned session %q came back from the %s lookup", row.SessionID.String, tc.name)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("lookup failed for an unrelated reason, so this proves nothing: %v", err)
			}
		})
	}

	// Control: the same shape with a resume-safe failure DOES return the
	// session, so a passing assertion above means "the poison was seen", not
	// "this lookup never returns anything".
	other := newThreadScopeFixture(t, "poisoned-control")
	other.run(t, "sess-safe", other.threadOne, "completed", testutil.Cols{
		"started_at":   at("now() - interval '20 minutes'"),
		"completed_at": at("now() - interval '20 minutes'"),
	})
	other.run(t, "sess-safe", "", "failed", testutil.Cols{
		"failure_reason": "timeout",
		"started_at":     at("now() - interval '5 minutes'"),
		"completed_at":   at("now() - interval '5 minutes'"),
	})
	row, err := other.lookup(t, other.threadOne)
	if err != nil {
		t.Fatalf("resume-safe session was excluded: %v", err)
	}
	if row.SessionID.String != "sess-safe" {
		t.Fatalf("resume-safe lookup returned %q, want sess-safe", row.SessionID.String)
	}
}
