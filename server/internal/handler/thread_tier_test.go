package handler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/internal/testutil"
)

// M-662: an Agent-Role woken by a comment in a thread soft-reuses that thread's
// tier. These tests drive the real enqueue path with a Role, two role-keyed
// tiers and comment threads, so the preference, every fallback reason, the
// manual-only owner gate and retry/coalescing are all exercised end to end.

func threadRootAndReply(t *testing.T, fix roleRunFixture) (string, string) {
	t.Helper()
	root := dbfx.Comment(t, fix.issueID, "thread root "+fmt.Sprint(time.Now().UnixNano()))
	reply := dbfx.Comment(t, fix.issueID, "reply in thread", testutil.Cols{"parent_id": root})
	return root, reply
}

func seedThreadRun(t *testing.T, fix roleRunFixture, commentID, tierID, runtimeID, status string) string {
	t.Helper()
	return dbfx.Task(t, fix.roleID, testutil.Cols{
		"issue_id":           fix.issueID,
		"trigger_comment_id": commentID,
		"tier_id":            tierID,
		"runtime_id":         runtimeID,
		"status":             status,
	})
}

func replyInThread(t *testing.T, fix roleRunFixture, root, content string, authorID string) string {
	t.Helper()
	cols := testutil.Cols{"parent_id": root}
	if authorID != "" {
		cols["author_id"] = authorID
	}
	return dbfx.Comment(t, fix.issueID, content, cols)
}

func TestThreadTierStep1RoleLatestRun(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	root, first := threadRootAndReply(t, fix)
	if _, err := testHandler.TaskService.EnqueueTaskForMentionWithTier(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(first), service.OriginNamed,
		service.TierTriggerOverride{TierID: parseUUID(fix.tierB), Requester: parseUUID(testUserID)}); err != nil {
		t.Fatalf("seed explicit run on tier B: %v", err)
	}
	second := replyInThread(t, fix, root, "plain reply", "")
	task, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(second))
	if err != nil {
		t.Fatalf("plain reply enqueue: %v", err)
	}
	if uuidToString(task.TierID) != fix.tierB {
		t.Fatalf("reused tier = %s, want the thread's latest run tier %s", uuidToString(task.TierID), fix.tierB)
	}
	if task.TierExplicit {
		t.Fatal("a reused thread tier must not be stamped tier_explicit")
	}
	if uuidToString(task.RuntimeID) != fix.rtB {
		t.Fatalf("reused runtime = %s, want %s", uuidToString(task.RuntimeID), fix.rtB)
	}
}

func TestThreadTierStep2LatestExplicitPickInThread(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	plainAgent := dbfx.Agent(t, "m662-plain-picker", fix.rtA)
	root := dbfx.Comment(t, fix.issueID, "m662 shared thread")
	pick := replyInThread(t, fix, root, "agent picks tier B", "")
	// A plain Agent's explicit pick lands in the thread but is not this Role's run.
	if _, err := testHandler.TaskService.EnqueueTaskForMentionWithTier(ctx, fix.issue(t), parseUUID(plainAgent), parseUUID(pick), service.OriginNamed,
		service.TierTriggerOverride{TierID: parseUUID(fix.tierB), Requester: parseUUID(testUserID)}); err != nil {
		t.Fatalf("seed explicit pick on tier B: %v", err)
	}
	reply := replyInThread(t, fix, root, "plain Role wake", "")
	task, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(reply))
	if err != nil {
		t.Fatalf("plain reply enqueue: %v", err)
	}
	if uuidToString(task.TierID) != fix.tierB {
		t.Fatalf("reused tier = %s, want the thread's explicit pick %s", uuidToString(task.TierID), fix.tierB)
	}
	if task.TierExplicit {
		t.Fatal("a reused thread tier must not be stamped tier_explicit")
	}
}

func TestThreadTierFallsBackToAuto(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, fix roleRunFixture)
	}{
		{
			name: "disabled tier",
			edit: func(t *testing.T, fix roleRunFixture) {
				dbfx.Exec(t, `UPDATE model_tier SET enabled = false WHERE id = $1`, fix.tierB)
			},
		},
		{
			name: "tier outside the Role list",
			edit: func(t *testing.T, fix roleRunFixture) {
				dbfx.Exec(t, `DELETE FROM model_tier_role WHERE tier_id = $1 AND role = 'engineer'`, fix.tierB)
			},
		},
		{
			name: "no claimable member",
			edit: func(t *testing.T, fix roleRunFixture) {
				dbfx.Exec(t, `UPDATE model_tier SET provider_slots = 1 WHERE id = $1`, fix.tierB)
				occupier := dbfx.Comment(t, fix.issueID, "occupy B slot")
				seedThreadRun(t, fix, occupier, fix.tierB, fix.rtB, "running")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fix := setupRoleRun(t, 99, false)
			ctx := context.Background()
			root, first := threadRootAndReply(t, fix)
			seedThreadRun(t, fix, first, fix.tierB, fix.rtB, "completed")
			tc.edit(t, fix)
			reply := replyInThread(t, fix, root, "plain reply", "")
			task, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(reply))
			if err != nil {
				t.Fatalf("plain reply enqueue: %v", err)
			}
			if uuidToString(task.TierID) != fix.tierA {
				t.Fatalf("fell back to tier %s, want auto tier A %s", uuidToString(task.TierID), fix.tierA)
			}
		})
	}
}

func TestThreadTierManualOnlyOwnerGate(t *testing.T) {
	ctx := context.Background()
	admin := dbfx.User(t, "m662 admin", fmt.Sprintf("m662-admin-%d@multica.test", time.Now().UnixNano()))
	dbfx.Member(t, testWorkspaceID, admin, "admin")

	for _, tc := range []struct {
		name       string
		authorID   string
		seedTierID func(fix roleRunFixture) string
		explicit   bool
		wantReused bool
	}{
		// M-779: an auto run on a manual-only tier never carries it over —
		// even the owner cannot auto-spend it on an untagged trigger.
		{name: "admin author cannot spend manual-only auto tier", authorID: admin, seedTierID: func(fix roleRunFixture) string {
			return fix.tierB
		}, explicit: false, wantReused: false},
		{name: "owner author cannot auto-spend manual-only auto tier", authorID: testUserID, seedTierID: func(fix roleRunFixture) string {
			return fix.tierB
		}, explicit: false, wantReused: false},
		// M-798: the Role's own explicit #tier pick in the thread carries a
		// manual-only tier over to an untagged owner reply.
		{name: "owner reply reuses Role's own explicit manual-only pick", authorID: testUserID, seedTierID: func(fix roleRunFixture) string {
			return fix.tierB
		}, explicit: true, wantReused: true},
		{name: "admin author cannot spend Role's explicit manual-only pick", authorID: admin, seedTierID: func(fix roleRunFixture) string {
			return fix.tierB
		}, explicit: true, wantReused: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := setupRoleRun(t, 99, false)
			dbfx.Exec(t, `UPDATE model_tier SET manual_only = true WHERE id = $1`, fix.tierB)
			root := dbfx.Comment(t, fix.issueID, "manual-only thread")
			seedCols := testutil.Cols{"issue_id": fix.issueID, "trigger_comment_id": root, "tier_id": tc.seedTierID(fix), "runtime_id": fix.rtB, "status": "completed"}
			if tc.explicit {
				seedCols["tier_explicit"] = true
			}
			dbfx.Task(t, fix.roleID, seedCols)
			reply := replyInThread(t, fix, root, "reply", tc.authorID)
			task, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(reply))
			if err != nil {
				t.Fatalf("reply enqueue: %v", err)
			}
			want := fix.tierA
			if tc.wantReused {
				want = fix.tierB
			}
			if uuidToString(task.TierID) != want {
				t.Fatalf("tier = %s, want %s", uuidToString(task.TierID), want)
			}
		})
	}
}

func TestThreadTierExplicitPickWins(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	root := dbfx.Comment(t, fix.issueID, "explicit-over-thread thread")
	seedThreadRun(t, fix, root, fix.tierB, fix.rtB, "completed")
	reply := replyInThread(t, fix, root, "explicit A despite thread B", "")
	task, err := testHandler.TaskService.EnqueueTaskForMentionWithTier(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(reply), service.OriginNamed,
		service.TierTriggerOverride{TierID: parseUUID(fix.tierA), Requester: parseUUID(testUserID)})
	if err != nil {
		t.Fatalf("explicit pick enqueue: %v", err)
	}
	if uuidToString(task.TierID) != fix.tierA || !task.TierExplicit {
		t.Fatalf("explicit pick = tier %s explicit=%v, want A/true", uuidToString(task.TierID), task.TierExplicit)
	}
}

func TestThreadTierPlainAgentAndNewThreadUnchanged(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	// A fresh top-level comment has no earlier run in its thread → auto resolver.
	root := dbfx.Comment(t, fix.issueID, "new top-level thread")
	task, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(root))
	if err != nil {
		t.Fatalf("Role on a new thread: %v", err)
	}
	if uuidToString(task.TierID) != fix.tierA || task.TierExplicit {
		t.Fatalf("new thread tier = %s explicit=%v, want A/false", uuidToString(task.TierID), task.TierExplicit)
	}
	// A plain Agent is never given a thread-tier preference.
	plain := dbfx.Agent(t, "m662-plain-agent", fix.rtA)
	plainTask, err := testHandler.TaskService.EnqueueTaskForMention(ctx, fix.issue(t), parseUUID(plain), parseUUID(root), service.OriginNamed)
	if err != nil {
		t.Fatalf("plain Agent wake: %v", err)
	}
	if uuidToString(plainTask.RuntimeID) != fix.rtA || plainTask.TierID.Valid {
		t.Fatalf("plain Agent stamp runtime=%s tier=%+v, want %s/no tier", uuidToString(plainTask.RuntimeID), plainTask.TierID, fix.rtA)
	}
}

func TestThreadTierRestampKeepsPreference(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	dbfx.Exec(t, `UPDATE model_tier SET provider_slots = 1 WHERE id IN ($1, $2)`, fix.tierA, fix.tierB)
	root := dbfx.Comment(t, fix.issueID, "restamp thread")
	seedThreadRun(t, fix, root, fix.tierB, fix.rtB, "completed")
	dbfx.Task(t, fix.roleID, testutil.Cols{"issue_id": fix.issueID, "runtime_id": fix.rtA, "tier_id": fix.tierA, "status": "running"})
	occupyB := dbfx.Task(t, fix.roleID, testutil.Cols{"issue_id": fix.issueID, "runtime_id": fix.rtB, "tier_id": fix.tierB, "status": "running"})
	reply := replyInThread(t, fix, root, "reply while both tiers full", "")
	parked, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(reply))
	if err != nil {
		t.Fatalf("parked reply enqueue: %v", err)
	}
	if !parked.TierParked || parked.RuntimeID.Valid || parked.TierID.Valid {
		t.Fatalf("full tiers must park a runtimeless row: %+v", parked)
	}
	// Free only tier B. The auto resolver still cannot use full tier A, but the
	// soft thread preference can now claim B: a lost preference would stay parked.
	dbfx.Exec(t, `DELETE FROM agent_task_queue WHERE id = $1`, occupyB)
	found := false
	for _, row := range testHandler.TaskService.RestampRuntimelessTierTasks(ctx) {
		if uuidToString(row.ID) == uuidToString(parked.ID) {
			found = true
			if uuidToString(row.TierID) != fix.tierB {
				t.Fatalf("restamped tier = %s, want the thread's tier B", uuidToString(row.TierID))
			}
		}
	}
	if !found {
		t.Fatal("parked row with a thread preference was not restamped")
	}
}

func TestThreadTierCoalescesQueuedRun(t *testing.T) {
	fix := setupRoleRun(t, 99, false)
	ctx := context.Background()
	root := dbfx.Comment(t, fix.issueID, "coalescing thread")
	seedThreadRun(t, fix, root, fix.tierB, fix.rtB, "completed")
	first := replyInThread(t, fix, root, "first reply", "")
	if _, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(first)); err != nil {
		t.Fatalf("first reply enqueue: %v", err)
	}
	second := replyInThread(t, fix, root, "second reply", "")
	if _, err := testHandler.TaskService.EnqueueTaskForThreadParent(ctx, fix.issue(t), parseUUID(fix.roleID), parseUUID(second)); !errors.Is(err, service.ErrDuplicatePendingTask) {
		t.Fatalf("second reply on the reused tier err = %v, want ErrDuplicatePendingTask (no duplicate run)", err)
	}
	var queued int
	dbfx.QueryRow(t, `SELECT count(*) FROM agent_task_queue WHERE issue_id = $1 AND agent_id = $2 AND status = 'queued'`, fix.issueID, fix.roleID).Scan(&queued)
	if queued != 1 {
		t.Fatalf("queued runs in thread = %d, want 1 (the second reply coalesced)", queued)
	}
}
