package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

func writeAutopilotReuseArtifacts(t *testing.T, workDir, wsID, agentID, autopilotID, sessionKey string) {
	t.Helper()
	markerPath := filepath.Join(workDir, execenv.TaskContextMarkerRelPath)
	if err := os.MkdirAll(filepath.Dir(markerPath), 0o755); err != nil {
		t.Fatalf("mkdir marker dir: %v", err)
	}
	marker := `{"managed_by":"` + execenv.TaskContextMarkerManagedBy + `","agent_id":"` + agentID + `"`
	if autopilotID != "" {
		marker += `,"autopilot_id":"` + autopilotID + `"`
	}
	if sessionKey != "" {
		marker += `,"autopilot_session_key":"` + sessionKey + `"`
	}
	marker += `}`
	if err := os.WriteFile(markerPath, []byte(marker), 0o644); err != nil {
		t.Fatalf("write marker: %v", err)
	}
	if err := execenv.WriteManagedEnvProvenance(filepath.Dir(workDir), execenv.ManagedEnvProvenance{
		WorkspaceID:         wsID,
		AutopilotID:         autopilotID,
		AutopilotSessionKey: sessionKey,
		AgentID:             agentID,
	}); err != nil {
		t.Fatalf("write provenance: %v", err)
	}
}

// Autopilot and orchestrator wake tasks (no issue/chat/doc ID) may reuse a
// prior managed workdir only when both provenance and task-context marker match
// the task's session key (or autopilot ID when no session key is set), and must
// fail closed on wrong keys or mixed scopes (M-1209).
func TestShouldReusePriorWorkdirAutopilotSessionKeyAndRefusal(t *testing.T) {
	t.Parallel()

	t.Run("shared session group across different autopilot IDs", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		workDir := filepath.Join(root, "ws-orch", "12345678", "workdir")
		writeAutopilotReuseArtifacts(t, workDir, "ws-orch", "agent-orch", "ap-l1", "group:orchestrator")

		// L2 tick with same group key reuses L1's workdir even with a different autopilot ID.
		task := leaderReuseTestTask("task-l2")
		task.WorkspaceID = "ws-orch"
		task.IssueID = ""
		task.AgentID = "agent-orch"
		task.AutopilotID = "ap-l2"
		task.AutopilotSessionKey = "group:orchestrator"
		task.IsLeaderTask = false
		task.PriorWorkDir = workDir
		if _, ok := shouldReusePriorWorkdir(task, nil, root); !ok {
			t.Fatalf("shared-group autopilot task did not reuse matching workdir %q", workDir)
		}

		// Wrong session key is refused.
		task.AutopilotSessionKey = "group:other"
		if _, ok := shouldReusePriorWorkdir(task, nil, root); ok {
			t.Fatal("autopilot task reused a workdir with a different session key")
		}

		// Fallback by AutopilotID alone must NOT match a workdir scoped to a session group.
		task.AutopilotSessionKey = ""
		task.AutopilotID = "ap-l1"
		if _, ok := shouldReusePriorWorkdir(task, nil, root); ok {
			t.Fatal("autopilot task without session key reused a group-scoped workdir")
		}
	})

	t.Run("autopilot ID only when no session key is set", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		workDir := filepath.Join(root, "ws-ap", "12345678", "workdir")
		writeAutopilotReuseArtifacts(t, workDir, "ws-ap", "agent-ap", "ap-1", "")

		task := leaderReuseTestTask("task-ap-1")
		task.WorkspaceID = "ws-ap"
		task.IssueID = ""
		task.AgentID = "agent-ap"
		task.AutopilotID = "ap-1"
		task.IsLeaderTask = false
		task.PriorWorkDir = workDir
		if _, ok := shouldReusePriorWorkdir(task, nil, root); !ok {
			t.Fatalf("autopilot task did not reuse its own workdir %q", workDir)
		}

		// Wrong autopilot ID is refused.
		task.AutopilotID = "ap-2"
		if _, ok := shouldReusePriorWorkdir(task, nil, root); ok {
			t.Fatal("autopilot task reused a workdir belonging to another autopilot")
		}

		// Wrong agent ID is refused.
		task.AutopilotID = "ap-1"
		task.AgentID = "agent-other"
		if _, ok := shouldReusePriorWorkdir(task, nil, root); ok {
			t.Fatal("autopilot task reused a workdir belonging to another agent")
		}

		// Session-keyed task must NOT match a provenance lacking that session key.
		task.AgentID = "agent-ap"
		task.AutopilotSessionKey = "autopilot:ap-1"
		if _, ok := shouldReusePriorWorkdir(task, nil, root); ok {
			t.Fatal("session-keyed task reused a workdir without matching session key")
		}
	})
}

// Terminal session-keyed autopilot-run env roots survive GC until GCTTL so the
// next tick can reuse them; unkeyed/fresh, non-completed, and expired keyed
// roots are cleaned (M-1209).
func TestGCDecisionAutopilotRunRetainsSessionKeyedEnvRoot(t *testing.T) {
	t.Parallel()

	d := &Daemon{cfg: Config{GCTTL: 2 * time.Hour}}
	now := time.Now().UTC()

	t.Run("completed keyed run survives GC and is then reused", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		envRoot := filepath.Join(root, "ws-orch", "run-keyed")
		workDir := filepath.Join(envRoot, "workdir")
		writeAutopilotReuseArtifacts(t, workDir, "ws-orch", "agent-orch", "ap-l1", "group:orchestrator")
		if err := execenv.WriteGCMeta(envRoot, execenv.GCMeta{
			Kind:           execenv.GCKindAutopilotRun,
			AutopilotRunID: "run-1",
			CompletedAt:    now.Add(-30 * time.Minute),
		}, nil); err != nil {
			t.Fatalf("write gc meta: %v", err)
		}

		action, _ := d.gcDecisionAutopilotRunResult(envRoot, GCCheckResult{Found: true, Status: "completed", UpdatedAt: now}, nil)
		if action != gcActionSkip {
			t.Fatalf("gc action = %v, want gcActionSkip for fresh session-keyed autopilot run", action)
		}

		next := leaderReuseTestTask("task-l2")
		next.WorkspaceID = "ws-orch"
		next.IssueID = ""
		next.AgentID = "agent-orch"
		next.AutopilotID = "ap-l2"
		next.AutopilotSessionKey = "group:orchestrator"
		next.IsLeaderTask = false
		next.PriorWorkDir = workDir
		if _, ok := shouldReusePriorWorkdir(next, nil, root); !ok {
			t.Fatalf("retained session-keyed workdir %q was not reusable after GC decision", workDir)
		}
	})

	t.Run("unkeyed fresh completed run is cleaned immediately", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		envRoot := filepath.Join(root, "ws-orch", "run-fresh")
		writeAutopilotReuseArtifacts(t, filepath.Join(envRoot, "workdir"), "ws-orch", "agent-orch", "ap-l3", "")
		if err := execenv.WriteGCMeta(envRoot, execenv.GCMeta{
			Kind:           execenv.GCKindAutopilotRun,
			AutopilotRunID: "run-fresh",
			CompletedAt:    now.Add(-5 * time.Minute),
		}, nil); err != nil {
			t.Fatalf("write gc meta: %v", err)
		}

		action, _ := d.gcDecisionAutopilotRunResult(envRoot, GCCheckResult{Found: true, Status: "completed", UpdatedAt: now}, nil)
		if action != gcActionClean {
			t.Fatalf("gc action = %v, want gcActionClean for unkeyed/fresh autopilot run", action)
		}
	})

	t.Run("expired keyed run past GCTTL is cleaned", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		envRoot := filepath.Join(root, "ws-orch", "run-expired")
		writeAutopilotReuseArtifacts(t, filepath.Join(envRoot, "workdir"), "ws-orch", "agent-orch", "ap-l1", "group:orchestrator")
		expiredMeta := `{"kind":"` + string(execenv.GCKindAutopilotRun) + `","autopilot_run_id":"run-expired","completed_at":"` + now.Add(-3*time.Hour).Format(time.RFC3339) + `"}`
		if err := os.WriteFile(filepath.Join(envRoot, ".gc_meta.json"), []byte(expiredMeta), 0o644); err != nil {
			t.Fatalf("write expired gc meta: %v", err)
		}

		action, _ := d.gcDecisionAutopilotRunResult(envRoot, GCCheckResult{Found: true, Status: "completed", UpdatedAt: now.Add(-3 * time.Hour)}, nil)
		if action != gcActionClean {
			t.Fatalf("gc action = %v, want gcActionClean for expired session-keyed autopilot run", action)
		}
	})

	t.Run("failed keyed run is cleaned immediately", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		envRoot := filepath.Join(root, "ws-orch", "run-failed")
		writeAutopilotReuseArtifacts(t, filepath.Join(envRoot, "workdir"), "ws-orch", "agent-orch", "ap-l1", "group:orchestrator")
		action, _ := d.gcDecisionAutopilotRunResult(envRoot, GCCheckResult{Found: true, Status: "failed", UpdatedAt: now}, nil)
		if action != gcActionClean {
			t.Fatalf("gc action = %v, want gcActionClean for failed session-keyed autopilot run", action)
		}
	})
}

// TestAutopilotPrepareReusePrepareChain verifies the real Prepare -> Reuse ->
// shouldReusePriorWorkdir flow so tick 3 stays warm instead of losing
// autopilot_id / autopilot_session_key when Reuse rewrites the marker (M-1209).
func TestAutopilotPrepareReusePrepareChain(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	tick1Ctx := execenv.TaskContextForEnv{
		AgentID:             "agent-orch",
		AgentName:           "Orchestrator",
		AutopilotRunID:      "run-1",
		AutopilotID:         "ap-l1",
		AutopilotSessionKey: "group:orchestrator",
	}
	env1, err := execenv.Prepare(execenv.PrepareParams{
		WorkspacesRoot: root,
		WorkspaceID:    "ws-orch",
		TaskID:         "task-1",
		Provider:       "claude",
		Task:           tick1Ctx,
	}, logger)
	if err != nil {
		t.Fatalf("Prepare tick 1: %v", err)
	}

	tick2 := leaderReuseTestTask("task-2")
	tick2.WorkspaceID = "ws-orch"
	tick2.IssueID = ""
	tick2.AgentID = "agent-orch"
	tick2.AutopilotID = "ap-l2"
	tick2.AutopilotSessionKey = "group:orchestrator"
	tick2.IsLeaderTask = false
	tick2.PriorWorkDir = env1.WorkDir
	if _, ok := shouldReusePriorWorkdir(tick2, nil, root); !ok {
		t.Fatalf("tick 2 shouldReusePriorWorkdir declined Prepare workdir %q", env1.WorkDir)
	}

	env2 := execenv.Reuse(execenv.ReuseParams{
		WorkspacesRoot: root,
		WorkDir:        env1.WorkDir,
		Provider:       "claude",
		Task: execenv.TaskContextForEnv{
			AgentID:             "agent-orch",
			AgentName:           "Orchestrator",
			AutopilotRunID:      "run-2",
			AutopilotID:         "ap-l2",
			AutopilotSessionKey: "group:orchestrator",
		},
	}, logger)
	if env2 == nil {
		t.Fatal("Reuse tick 2 returned nil")
	}

	tick3 := tick2
	tick3.ID = "task-3"
	tick3.AutopilotID = "ap-l1"
	if _, ok := shouldReusePriorWorkdir(tick3, nil, root); !ok {
		t.Fatalf("tick 3 shouldReusePriorWorkdir declined workdir %q after Reuse rewrote marker", env2.WorkDir)
	}
}
