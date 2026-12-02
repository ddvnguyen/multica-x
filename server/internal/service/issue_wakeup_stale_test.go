package service

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// wakeAge makes the issue and everything recorded on it older than the limit.
func wakeAge(t *testing.T, f principalFixture, issue pgtype.UUID) {
	t.Helper()
	f.Exec(t, "UPDATE issue SET created_at=now()-interval '100 hours' WHERE id=$1", issue)
	f.Exec(t, "UPDATE activity_log SET created_at=now()-interval '80 hours' WHERE issue_id=$1", issue)
}

func wakeDueTimer(t *testing.T, f principalFixture, s *IssueWakeupService, issue pgtype.UUID, agent string) db.IssueWakeup {
	t.Helper()
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "every", Mode: "continuous", IntervalSeconds: 3600, Instruction: "Check again"})
	f.Exec(t, "UPDATE issue_wakeup SET next_fire_at=now()-interval '1 second' WHERE id=$1", w.ID)
	return w
}

func wakeAssertBlocked(t *testing.T, f principalFixture, w db.IssueWakeup, reason string) {
	t.Helper()
	got, err := f.q.GetIssueWakeup(context.Background(), db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || !got.DisabledAt.Valid || got.LastError.String != wakeupBlockMessages[reason] {
		t.Fatalf("enabled=%v disabled=%v last_error=%q", got.Enabled, got.DisabledAt.Valid, got.LastError.String)
	}
	if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1 AND status<>'cancelled' AND status<>'failed'", util.UUIDToString(w.ID)); n != 0 {
		t.Fatalf("%d wakeup runs left", n)
	}
	if n := f.Count(t, "SELECT count(*) FROM issue_wakeup_receipt WHERE wakeup_id=$1 AND processed_at IS NULL", w.ID); n != 0 {
		t.Fatalf("%d inputs left", n)
	}
	if n := f.Count(t, "SELECT count(*) FROM activity_log WHERE issue_id=$1 AND action=$2 AND details->>'reason'=$3", w.IssueID, wakeupActivityPaused, reason); n != 1 {
		t.Fatalf("%d timeline entries for %s", n, reason)
	}
}

func TestIssueWakeupStaleTimerIsDisabled(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	w := wakeDueTimer(t, f, s, issue, agent)
	wakeAge(t, f, issue)
	wakeDispatch(t, s, w)
	wakeDispatch(t, s, w)
	wakeAssertBlocked(t, f, w, wakeupPausedStale)
}

func TestIssueWakeupStaleTimeoutWakeIsDisabled(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, ExpiresInSeconds: 3600, OnTimeout: "wake", Instruction: "Escalate"})
	f.Exec(t, "UPDATE issue_wakeup SET expires_at=now()-interval '1 second' WHERE id=$1", w.ID)
	wakeAge(t, f, issue)
	wakeDispatch(t, s, w)
	wakeAssertBlocked(t, f, w, wakeupPausedStale)
}

func TestIssueWakeupFreshTimerFires(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	w := wakeDueTimer(t, f, s, issue, agent)
	wakeDispatch(t, s, w)
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("fresh timer queued %d runs", n)
	}
}

func TestIssueWakeupMemberCommentOnStaleIssueFires(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	w := wakeCreate(t, f, s, issue, WakeupInput{AgentID: agent, Kind: "event", EventTypes: []string{"comment.created"}, Instruction: "Reply"})
	wakeAge(t, f, issue)
	f.Comment(t, util.UUIDToString(issue), "any news?")
	wakeDispatch(t, s, w)
	if n := wakeRuns(t, f, w.ID); n != 1 {
		t.Fatalf("member comment queued %d runs", n)
	}
}

// Everything here happened within the limit, and none of it is real activity.
func TestIssueWakeupAgentNotesAndFailedRunsLeaveIssueStale(t *testing.T) {
	f, s, issue, agent := wakeFixture(t)
	w := wakeDueTimer(t, f, s, issue, agent)
	wakeAge(t, f, issue)
	for _, run := range []struct{ status, context string }{
		{"completed", `{"wakeup_id":"` + util.UUIDToString(w.ID) + `"}`},
		{"failed", "{}"},
		{"cancelled", "{}"},
	} {
		f.Exec(t, "INSERT INTO agent_task_queue(id,agent_id,issue_id,status,context,completed_at) VALUES(gen_random_uuid(),$1,$2,$3,$4::jsonb,now())", agent, issue, run.status, run.context)
	}
	f.Exec(t, "INSERT INTO comment(issue_id,workspace_id,author_type,author_id,content,type) VALUES($1,$2,'agent',$3,'no change','comment'),($1,$2,'system',$3,'note','system')", issue, f.WorkspaceID, agent)
	wakeDispatch(t, s, w)
	if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1 AND status='queued'", util.UUIDToString(w.ID)); n != 0 {
		t.Fatalf("stale issue queued %d runs", n)
	}
	got, err := f.q.GetIssueWakeup(context.Background(), db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || !strings.Contains(got.LastError.String, "72 hours") {
		t.Fatalf("enabled=%v last_error=%q", got.Enabled, got.LastError.String)
	}
}

func TestIssueWakeupRealActivitySourcesKeepIssueFresh(t *testing.T) {
	for name, record := range map[string]func(*testing.T, principalFixture, pgtype.UUID, string){
		"status change": func(t *testing.T, f principalFixture, issue pgtype.UUID, agent string) {
			f.Exec(t, "INSERT INTO activity_log(id,workspace_id,issue_id,actor_type,actor_id,action,details) VALUES(gen_random_uuid(),$1,$2,'agent',$3,'status_changed','{}')", f.WorkspaceID, issue, agent)
		},
		"completed run": func(t *testing.T, f principalFixture, issue pgtype.UUID, agent string) {
			f.Exec(t, "INSERT INTO agent_task_queue(id,agent_id,issue_id,status,completed_at) VALUES(gen_random_uuid(),$1,$2,'completed',now())", agent, issue)
		},
		"linked pull request": func(t *testing.T, f principalFixture, issue pgtype.UUID, agent string) {
			var pr string
			if err := f.Pool.QueryRow(context.Background(), "INSERT INTO github_pull_request(workspace_id,installation_id,repo_owner,repo_name,pr_number,title,state,html_url,pr_created_at,pr_updated_at) VALUES($1,1,'o','r',706,'t','open','https://example.test/pr',now()-interval '90 hours',now()) RETURNING id", f.WorkspaceID).Scan(&pr); err != nil {
				t.Fatal(err)
			}
			f.Cleanup(t, "DELETE FROM github_pull_request WHERE id=$1", pr)
			f.Cleanup(t, "DELETE FROM issue_pull_request WHERE issue_id=$1", issue)
			f.Exec(t, "INSERT INTO issue_pull_request(issue_id,pull_request_id,linked_at) VALUES($1,$2,now()-interval '90 hours')", issue, pr)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, s, issue, agent := wakeFixture(t)
			w := wakeDueTimer(t, f, s, issue, agent)
			wakeAge(t, f, issue)
			record(t, f, issue, agent)
			wakeDispatch(t, s, w)
			if n := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1 AND status='queued'", util.UUIDToString(w.ID)); n != 1 {
				t.Fatalf("queued %d runs", n)
			}
		})
	}
}

// A person's change to a rule is activity on its issue; the same change made by
// an agent's wake run is not.
func TestIssueWakeupHandChangeByMemberOnlyKeepsRuleFiring(t *testing.T) {
	changes := map[string]func(context.Context, *IssueWakeupService, db.IssueWakeup, pgtype.UUID, pgtype.UUID) error{
		"re-enable": func(ctx context.Context, s *IssueWakeupService, w db.IssueWakeup, member, source pgtype.UUID) error {
			_, err := s.Enable(ctx, w.IssueID, member, source, w.ID, WakeupEnableInput{Revision: w.Revision})
			return err
		},
		"edit": func(ctx context.Context, s *IssueWakeupService, w db.IssueWakeup, member, source pgtype.UUID) error {
			_, err := s.Save(ctx, w.IssueID, member, source, w.ID, WakeupInput{AgentID: util.UUIDToString(w.AgentID), Kind: "every", Mode: "continuous", IntervalSeconds: 7200, Instruction: "Check later"})
			return err
		},
		"edit instruction": func(ctx context.Context, s *IssueWakeupService, w db.IssueWakeup, member, source pgtype.UUID) error {
			return s.EditInstruction(ctx, w.IssueID, w.ID, member, source, WakeupInstructionInput{Instruction: "New text", ExpectedInstruction: w.Instruction, Revision: w.Revision})
		},
		"wake now": func(ctx context.Context, s *IssueWakeupService, w db.IssueWakeup, member, source pgtype.UUID) error {
			return s.Trigger(ctx, w.IssueID, w.ID, member, source)
		},
	}
	for name, change := range changes {
		for _, byAgent := range []bool{false, true} {
			actor := "member"
			if byAgent {
				actor = "agent wake run"
			}
			t.Run(name+" by "+actor, func(t *testing.T) {
				ctx := context.Background()
				f, s, issue, agent := wakeFixture(t)
				w := wakeDueTimer(t, f, s, issue, agent)
				wakeAge(t, f, issue)
				// Only a rule that was already turned off can be turned on.
				if name == "re-enable" || name == "edit" {
					wakeDispatch(t, s, w)
					wakeAssertBlocked(t, f, w, wakeupPausedStale)
					wakeAge(t, f, issue)
				}
				var source pgtype.UUID
				if byAgent {
					var task string
					if err := f.Pool.QueryRow(ctx, "INSERT INTO agent_task_queue(id,agent_id,issue_id,status,context,completed_at) VALUES(gen_random_uuid(),$1,$2,'completed',$3::jsonb,now()) RETURNING id", agent, issue, `{"wakeup_id":"`+util.UUIDToString(w.ID)+`"}`).Scan(&task); err != nil {
						t.Fatal(err)
					}
					source = parseTestUUID(t, task)
				}
				current, err := f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
				if err != nil {
					t.Fatal(err)
				}
				if err = change(ctx, s, current, parseTestUUID(t, f.UserID), source); err != nil {
					t.Fatal(err)
				}
				// The next scheduled firing, after any run the change started.
				f.Exec(t, "UPDATE agent_task_queue SET status='completed',completed_at=now() WHERE context->>'wakeup_id'=$1 AND status='queued'", util.UUIDToString(w.ID))
				f.Exec(t, "UPDATE issue_wakeup SET next_fire_at=now()-interval '1 second' WHERE id=$1 AND enabled", w.ID)
				changed, err := f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
				if err != nil {
					t.Fatal(err)
				}
				wakeDispatch(t, s, changed)
				got, err := f.q.GetIssueWakeup(ctx, db.GetIssueWakeupParams{ID: w.ID, WorkspaceID: w.WorkspaceID})
				if err != nil {
					t.Fatal(err)
				}
				queued := f.Count(t, "SELECT count(*) FROM agent_task_queue WHERE context->>'wakeup_id'=$1 AND status='queued'", util.UUIDToString(w.ID))
				if byAgent {
					if got.Enabled || queued != 0 {
						t.Fatalf("stale rule enabled=%v queued=%d", got.Enabled, queued)
					}
					if n := f.Count(t, "SELECT count(*) FROM activity_log WHERE issue_id=$1 AND actor_type='member' AND created_at>now()-interval '1 hour'", issue); n != 0 {
						t.Fatalf("agent change wrote %d member entries", n)
					}
				} else if !got.Enabled || queued != 1 {
					t.Fatalf("enabled=%v queued=%d last_error=%q", got.Enabled, queued, got.LastError.String)
				}
			})
		}
	}
}

func TestIssueWakeupClosedProjectIsDisabled(t *testing.T) {
	for name, closeProject := range map[string]string{
		"cancelled": "UPDATE project SET status='cancelled' WHERE id=$1",
		"archived":  "UPDATE project SET archived_at=now() WHERE id=$1",
	} {
		t.Run(name, func(t *testing.T) {
			f, s, issue, agent := wakeFixture(t)
			var project string
			if err := f.Pool.QueryRow(context.Background(), "INSERT INTO project(workspace_id,title) VALUES($1,'M-706') RETURNING id", f.WorkspaceID).Scan(&project); err != nil {
				t.Fatal(err)
			}
			f.Cleanup(t, "DELETE FROM project WHERE id=$1", project)
			f.Exec(t, "UPDATE issue SET project_id=$2 WHERE id=$1", issue, project)
			w := wakeDueTimer(t, f, s, issue, agent)
			wakeDispatch(t, s, w)
			if n := wakeRuns(t, f, w.ID); n != 1 {
				t.Fatalf("open project queued %d runs", n)
			}
			// The queued run has not started: closing the project withdraws it
			// at the next firing.
			f.Exec(t, closeProject, project)
			f.Exec(t, "UPDATE issue_wakeup SET next_fire_at=now()-interval '1 second' WHERE id=$1", w.ID)
			wakeDispatch(t, s, w)
			wakeAssertBlocked(t, f, w, wakeupPausedProjectClosed)
		})
	}
}
