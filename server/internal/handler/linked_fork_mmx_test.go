package handler

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/multica-ai/multica/server/internal/featureflags"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// Rec 1 (M-1059): the server offers a warm linked parent/child session as a
// native fork candidate (PriorForkParent*) for every SessionForkSupported
// provider when mmx_session_policy is on and the task has no session of its
// own. The daemon still decides warmth (decideWarmFork); these tests pin when
// the server may hand the candidate over at all.

const (
	linkedTestAgentID   = "11111111-1111-4111-8111-111111111111"
	linkedTestIssueID   = "22222222-2222-4222-8222-222222222222"
	linkedTestRuntimeID = "33333333-3333-4333-8333-333333333333"
	linkedTestOtherRun  = "44444444-4444-4444-8444-444444444444"
)

func linkedTestTask() *db.AgentTaskQueue {
	return &db.AgentTaskQueue{
		AgentID:   parseUUID(linkedTestAgentID),
		IssueID:   parseUUID(linkedTestIssueID),
		RuntimeID: parseUUID(linkedTestRuntimeID),
	}
}

func linkedWarmCandidate(runtimeID pgtype.UUID, endedAt time.Time) linkedPriorSessionCandidate {
	return linkedPriorSessionCandidate{
		issueID:           parseUUID(linkedTestIssueID),
		SessionID:         pgtype.Text{String: "sess-linked", Valid: true},
		WorkDir:           pgtype.Text{String: "/work/linked", Valid: true},
		TerminalAt:        pgtype.Timestamptz{Time: endedAt, Valid: true},
		runtimeID:         runtimeID,
		LastContextTokens: 120000,
		PriorModel:        "claude-opus-5-5",
	}
}

func runLinkedForkApply(
	t *testing.T,
	h *Handler,
	task *db.AgentTaskQueue,
	resp *AgentTaskResponse,
	provider string,
	candidate linkedPriorSessionCandidate,
	ok bool,
) (lookupCalls int, providerCalls int) {
	t.Helper()
	applyLinkedPriorForkParentWith(
		context.Background(), h, task, resp,
		func(context.Context, pgtype.UUID) string {
			providerCalls++
			return provider
		},
		func(_ context.Context, agentID, issueID, runtimeID pgtype.UUID) (linkedPriorSessionCandidate, bool) {
			lookupCalls++
			if agentID != task.AgentID || issueID != task.IssueID || runtimeID != task.RuntimeID {
				t.Errorf("linked lookup args = (%v, %v, %v), want the task's agent/issue/runtime", agentID, issueID, runtimeID)
			}
			return candidate, ok
		},
	)
	return lookupCalls, providerCalls
}

func TestLinkedForkParentPopulatesForSupportedProviders(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, provider := range []string{"claude", "codex", "opencode", "pi", "dsh"} {
		provider := provider
		t.Run(provider, func(t *testing.T) {
			t.Parallel()
			h := &Handler{}
			task := linkedTestTask()
			resp := &AgentTaskResponse{}
			candidate := linkedWarmCandidate(task.RuntimeID, endedAt)

			lookupCalls, _ := runLinkedForkApply(t, h, task, resp, provider, candidate, true)
			if lookupCalls != 1 {
				t.Fatalf("lookup calls = %d, want 1", lookupCalls)
			}
			if resp.PriorForkParentSessionID != "sess-linked" {
				t.Fatalf("PriorForkParentSessionID = %q, want sess-linked", resp.PriorForkParentSessionID)
			}
			if resp.PriorForkParentWorkDir != "/work/linked" {
				t.Fatalf("PriorForkParentWorkDir = %q, want /work/linked", resp.PriorForkParentWorkDir)
			}
			if resp.PriorForkParentEndedAt != endedAt.Format(time.RFC3339) {
				t.Fatalf("PriorForkParentEndedAt = %q, want %q", resp.PriorForkParentEndedAt, endedAt.Format(time.RFC3339))
			}
			if resp.PriorForkParentContextTokens != 120000 {
				t.Fatalf("PriorForkParentContextTokens = %d, want 120000", resp.PriorForkParentContextTokens)
			}
			if resp.PriorForkParentModel != "claude-opus-5-5" {
				t.Fatalf("PriorForkParentModel = %q, want claude-opus-5-5", resp.PriorForkParentModel)
			}
			if resp.PriorWorkDir != "/work/linked" {
				t.Fatalf("PriorWorkDir = %q, want /work/linked when empty", resp.PriorWorkDir)
			}
			// The dsh-only LinkedPriorSession* seed fields stay untouched.
			if resp.LinkedPriorSessionID != "" {
				t.Fatalf("LinkedPriorSessionID = %q, want untouched", resp.LinkedPriorSessionID)
			}
		})
	}
}

func TestLinkedForkParentKeepsExistingPriorWorkDir(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	h := &Handler{}
	task := linkedTestTask()
	resp := &AgentTaskResponse{PriorWorkDir: "/work/own"}
	runLinkedForkApply(t, h, task, resp, "claude", linkedWarmCandidate(task.RuntimeID, endedAt), true)
	if resp.PriorForkParentSessionID != "sess-linked" {
		t.Fatalf("PriorForkParentSessionID = %q, want sess-linked", resp.PriorForkParentSessionID)
	}
	if resp.PriorWorkDir != "/work/own" {
		t.Fatalf("PriorWorkDir = %q, want the existing /work/own", resp.PriorWorkDir)
	}
}

func TestLinkedForkParentSameIssueSessionWins(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		resp AgentTaskResponse
	}{
		{
			name: "same-issue session",
			resp: AgentTaskResponse{PriorSessionID: "sess-own", PriorWorkDir: "/work/own"},
		},
		{
			name: "same-issue thread fork",
			resp: AgentTaskResponse{PriorForkParentSessionID: "sess-thread-parent", PriorForkParentWorkDir: "/work/thread", PriorWorkDir: "/work/own"},
		},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &Handler{}
			task := linkedTestTask()
			resp := tc.resp
			lookupCalls, _ := runLinkedForkApply(t, h, task, &resp, "claude", linkedWarmCandidate(task.RuntimeID, endedAt), true)
			if lookupCalls != 0 {
				t.Fatalf("lookup calls = %d, want 0 when a same-issue session exists", lookupCalls)
			}
			if tc.resp.PriorSessionID != "" {
				if resp.PriorForkParentSessionID != "" {
					t.Fatalf("PriorForkParentSessionID = %q, want empty for same-issue session", resp.PriorForkParentSessionID)
				}
				if resp.PriorSessionID != "sess-own" {
					t.Fatalf("PriorSessionID = %q, want sess-own", resp.PriorSessionID)
				}
			} else {
				if resp.PriorForkParentSessionID != "sess-thread-parent" {
					t.Fatalf("PriorForkParentSessionID = %q, want sess-thread-parent", resp.PriorForkParentSessionID)
				}
				if resp.PriorForkParentWorkDir != "/work/thread" {
					t.Fatalf("PriorForkParentWorkDir = %q, want /work/thread", resp.PriorForkParentWorkDir)
				}
			}
			if resp.PriorWorkDir != "/work/own" {
				t.Fatalf("PriorWorkDir = %q, want /work/own", resp.PriorWorkDir)
			}
		})
	}
}

func TestLinkedForkParentIgnoresCrossRuntimeLinkedSession(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	h := &Handler{}
	task := linkedTestTask()
	resp := &AgentTaskResponse{}
	candidate := linkedWarmCandidate(parseUUID(linkedTestOtherRun), endedAt)
	runLinkedForkApply(t, h, task, resp, "claude", candidate, true)
	if resp.PriorForkParentSessionID != "" {
		t.Fatalf("PriorForkParentSessionID = %q, want empty for a cross-runtime linked session", resp.PriorForkParentSessionID)
	}
	if resp.PriorForkParentWorkDir != "" || resp.PriorForkParentEndedAt != "" || resp.PriorForkParentContextTokens != 0 || resp.PriorForkParentModel != "" {
		t.Fatalf("cross-runtime linked session leaked fields: %+v", resp)
	}
	if resp.PriorWorkDir != "" {
		t.Fatalf("PriorWorkDir = %q, want empty for a cross-runtime linked session", resp.PriorWorkDir)
	}
}

func TestLinkedForkParentSkipsUnsupportedProviders(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, provider := range []string{"omp", "hermes", ""} {
		provider := provider
		t.Run("provider="+provider, func(t *testing.T) {
			t.Parallel()
			h := &Handler{}
			task := linkedTestTask()
			resp := &AgentTaskResponse{}
			lookupCalls, _ := runLinkedForkApply(t, h, task, resp, provider, linkedWarmCandidate(task.RuntimeID, endedAt), true)
			if lookupCalls != 0 {
				t.Fatalf("lookup calls = %d, want 0 for unsupported provider %q", lookupCalls, provider)
			}
			if resp.PriorForkParentSessionID != "" {
				t.Fatalf("PriorForkParentSessionID = %q, want empty for unsupported provider %q", resp.PriorForkParentSessionID, provider)
			}
			if resp.PriorWorkDir != "" {
				t.Fatalf("PriorWorkDir = %q, want empty for unsupported provider %q", resp.PriorWorkDir, provider)
			}
		})
	}
}

func TestLinkedForkParentSuppressedWhenFlagOff(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	static := featureflag.NewStaticProvider()
	static.Set(featureflags.MmxSessionPolicy, featureflag.Rule{Default: false})
	h := &Handler{FeatureFlags: featureflag.NewService(static)}
	task := linkedTestTask()
	resp := &AgentTaskResponse{}
	lookupCalls, _ := runLinkedForkApply(t, h, task, resp, "claude", linkedWarmCandidate(task.RuntimeID, endedAt), true)
	if lookupCalls != 0 {
		t.Fatalf("lookup calls = %d, want 0 when mmx_session_policy is off", lookupCalls)
	}
	if resp.PriorForkParentSessionID != "" || resp.PriorForkParentWorkDir != "" || resp.PriorForkParentEndedAt != "" ||
		resp.PriorForkParentContextTokens != 0 || resp.PriorForkParentModel != "" || resp.PriorWorkDir != "" {
		t.Fatalf("flag off still populated fields: %+v", resp)
	}
}

// TestLinkedPriorSessionCarriesForkFields is the DB-backed half: the extended
// linkedPriorSessionCandidate must carry the linked session's context tokens
// and prior model from GetLastTaskSession, and a newer linked session on
// another runtime must still be dropped before it reaches the fork contract.
func TestLinkedForkParentForcedFreshSkipped(t *testing.T) {
	t.Parallel()
	endedAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	h := &Handler{}
	task := linkedTestTask()
	task.ForceFreshSession = true
	resp := &AgentTaskResponse{}
	lookupCalls, _ := runLinkedForkApply(t, h, task, resp, "claude", linkedWarmCandidate(task.RuntimeID, endedAt), true)
	if lookupCalls != 0 {
		t.Fatalf("lookup calls = %d, want 0 for a forced-fresh task", lookupCalls)
	}
	if resp.PriorForkParentSessionID != "" || resp.PriorForkParentWorkDir != "" || resp.PriorForkParentEndedAt != "" ||
		resp.PriorForkParentContextTokens != 0 || resp.PriorForkParentModel != "" || resp.PriorWorkDir != "" {
		t.Fatalf("forced-fresh task still populated fields: %+v", resp)
	}
}

func TestLinkedPriorSessionCarriesForkFields(t *testing.T) {
	if testHandler == nil {
		t.Skip("database not available")
	}
	agentID, runtimeID := mul8188Agent(t)
	otherRuntimeID := dbfx.Runtime(t, "linked fork other runtime", testutil.Cols{"provider": "handler_test_runtime"})
	parentID := dbfx.Issue(t, "linked fork parent")
	childID := dbfx.Issue(t, "linked fork child", testutil.Cols{"parent_issue_id": parentID})
	grandchildID := dbfx.Issue(t, "linked fork grandchild", testutil.Cols{"parent_issue_id": childID})

	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     parentID,
		"runtime_id":   otherRuntimeID,
		"status":       "completed",
		"session_id":   "sess-other-runtime",
		"work_dir":     "/work/other",
		"started_at":   testutil.Raw("now() - interval '2 minutes'"),
		"completed_at": testutil.Raw("now() - interval '1 minute'"),
		"result":       testutil.Raw(`'{"last_context_tokens":999,"model":"other-model"}'::jsonb`),
	})
	dbfx.Task(t, agentID, testutil.Cols{
		"issue_id":     grandchildID,
		"runtime_id":   runtimeID,
		"status":       "completed",
		"session_id":   "sess-linked-warm",
		"work_dir":     "/work/linked",
		"started_at":   testutil.Raw("now() - interval '20 minutes'"),
		"completed_at": testutil.Raw("now() - interval '10 minutes'"),
		"result":       testutil.Raw(`'{"last_context_tokens":123456,"model":"claude-opus-5-5"}'::jsonb`),
	})

	got, ok := testHandler.linkedPriorSession(context.Background(), parseUUID(agentID), parseUUID(childID), parseUUID(runtimeID))
	if !ok {
		t.Fatal("linkedPriorSession found no candidate, want the same-runtime grandchild session")
	}
	if got.SessionID.String != "sess-linked-warm" {
		t.Fatalf("session = %q, want sess-linked-warm (other-runtime parent must be ignored)", got.SessionID.String)
	}
	if got.WorkDir.String != "/work/linked" || !got.TerminalAt.Valid {
		t.Fatalf("candidate workdir/terminal = (%q, %v), want /work/linked with a terminal time", got.WorkDir.String, got.TerminalAt.Valid)
	}
	if got.LastContextTokens != 123456 {
		t.Fatalf("LastContextTokens = %d, want 123456", got.LastContextTokens)
	}
	if got.PriorModel != "claude-opus-5-5" {
		t.Fatalf("PriorModel = %q, want claude-opus-5-5", got.PriorModel)
	}
}

func TestLinkedForkParentIgnoresMissingLinkedSession(t *testing.T) {
	t.Parallel()
	h := &Handler{}
	task := linkedTestTask()
	resp := &AgentTaskResponse{}
	runLinkedForkApply(t, h, task, resp, "claude", linkedPriorSessionCandidate{}, false)
	if resp.PriorForkParentSessionID != "" || resp.PriorWorkDir != "" {
		t.Fatalf("no linked session still populated fields: %+v", resp)
	}
	// A candidate with an invalid session id is rejected even when ok is true.
	runLinkedForkApply(t, h, task, resp, "claude", linkedPriorSessionCandidate{runtimeID: task.RuntimeID}, true)
	if resp.PriorForkParentSessionID != "" {
		t.Fatalf("invalid linked session id still populated: %+v", resp)
	}
}
