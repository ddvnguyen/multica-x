package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// Rec 1 (M-1059): the server offers a warm linked parent/child session through
// PriorForkParent* for every SessionForkSupported provider when the task has no
// session of its own. The daemon-side handoff goes through the real
// forkParentReachable gate with parent workdir != child workdir: Claude gets
// its cwd-keyed transcript copied into the child cwd's project dir, Pi passes
// by session file, and Codex / opencode stay degraded to fresh.

const linkedForkParentSessionID = "sess-linked-parent"

func linkedForkInput(now time.Time, provider, parentID, parentDir string, reachable bool) sessionStartInput {
	cfg := defaultSessionGateConfig()
	cfg.Scope = sessionGateScopeThread
	cfg.Policy = sessionGateForkOnNewThread
	cfg.ForkWhenWarm = true
	cfg.ForkMaxIdle = 15 * time.Minute
	return sessionStartInput{
		Now:                     now,
		Cfg:                     cfg,
		Provider:                provider,
		Model:                   "claude-opus-5-5",
		ForkParentSessionID:     parentID,
		ForkParentEndedAt:       now.Add(-10 * time.Minute).Format(time.RFC3339),
		ForkParentWorkDir:       parentDir,
		ForkParentContextTokens: 120000,
		ForkParentModel:         "claude-opus-5-5",
		ForkSupported:           true,
		ForkReachable:           reachable,
		Reachable:               func(dshSessionCandidate) bool { return true },
	}
}

func TestSessionStartLinkedParentWarmFork(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	taskLog := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("claude linked parent transcript migrates then forks warm", func(t *testing.T) {
		cfgDir := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
		parentDir := t.TempDir()
		childDir := t.TempDir()
		src := filepath.Join(cfgDir, "projects", encodeTranscriptCwd(parentDir), linkedForkParentSessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(src, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		task := Task{PriorForkParentSessionID: linkedForkParentSessionID, PriorForkParentWorkDir: parentDir}
		env := &execenv.Environment{WorkDir: childDir}

		// The real gate refuses an un-migrated parent from another issue's dir.
		if forkParentReachableWithTranscript("claude", linkedForkParentSessionID, parentDir, childDir, "", true, false, false, false) {
			t.Fatal("claude fork parent reachable before transcript migration")
		}

		migrated := migrateClaudeForkParentTranscript("claude", true, nil, nil, env, task, taskLog)
		if !migrated {
			t.Fatal("migrateClaudeForkParentTranscript = false, want true")
		}
		dst := filepath.Join(cfgDir, "projects", encodeTranscriptCwd(childDir), linkedForkParentSessionID+".jsonl")
		data, err := os.ReadFile(dst)
		if err != nil || string(data) != "{}\n" {
			t.Fatalf("migrated transcript = (%q, %v), want {}\\n", string(data), err)
		}

		reachable := forkParentReachableWithTranscript("claude", linkedForkParentSessionID, parentDir, childDir, "", true, false, false, migrated)
		if !reachable {
			t.Fatal("claude fork parent not reachable after transcript migration")
		}

		warm := decideSessionStart(linkedForkInput(now, "claude", linkedForkParentSessionID, parentDir, reachable))
		if warm.Verdict != sessionStartForkedWarm {
			t.Fatalf("warm linked parent verdict = %q, want %q (reason %q)", warm.Verdict, sessionStartForkedWarm, warm.Reason)
		}
		if warm.ForkParent != linkedForkParentSessionID {
			t.Fatalf("fork parent = %q, want %q", warm.ForkParent, linkedForkParentSessionID)
		}
		if warm.ResumeSessionID != "" {
			t.Fatalf("resume = %q, want none for a linked-parent fork", warm.ResumeSessionID)
		}

		cold := linkedForkInput(now, "claude", linkedForkParentSessionID, parentDir, reachable)
		cold.ForkParentEndedAt = now.Add(-16 * time.Minute).Format(time.RFC3339)
		if plan := decideSessionStart(cold); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "cold parent") {
			t.Fatalf("cold linked parent = (%q, %q), want fresh with cold parent", plan.Verdict, plan.Reason)
		}

		switched := linkedForkInput(now, "claude", linkedForkParentSessionID, parentDir, reachable)
		switched.ForkParentModel = "claude-sonnet-5-5"
		if plan := decideSessionStart(switched); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "model switched") {
			t.Fatalf("model-switched linked parent = (%q, %q), want fresh with model switched", plan.Verdict, plan.Reason)
		}

		overCeiling := linkedForkInput(now, "claude", linkedForkParentSessionID, parentDir, reachable)
		overCeiling.Cfg.ContextCeiling = 120000
		if plan := decideSessionStart(overCeiling); plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "at/above ceiling") {
			t.Fatalf("over-ceiling linked parent = (%q, %q), want fresh at/above ceiling", plan.Verdict, plan.Reason)
		}
	})

	t.Run("claude missing transcript stays fresh", func(t *testing.T) {
		cfgDir := t.TempDir()
		t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
		parentDir := t.TempDir()
		childDir := t.TempDir()
		task := Task{PriorForkParentSessionID: linkedForkParentSessionID, PriorForkParentWorkDir: parentDir}
		migrated := migrateClaudeForkParentTranscript("claude", true, nil, nil, &execenv.Environment{WorkDir: childDir}, task, taskLog)
		if migrated {
			t.Fatal("migration succeeded with no source transcript")
		}
		reachable := forkParentReachableWithTranscript("claude", linkedForkParentSessionID, parentDir, childDir, "", true, false, false, migrated)
		if reachable {
			t.Fatal("claude fork parent reachable with no transcript")
		}
		plan := decideSessionStart(linkedForkInput(now, "claude", linkedForkParentSessionID, parentDir, reachable))
		if plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "parent session store not reachable") {
			t.Fatalf("missing transcript = (%q, %q), want fresh with unreachable parent", plan.Verdict, plan.Reason)
		}
	})

	t.Run("pi linked parent forks by session file", func(t *testing.T) {
		parentDir := t.TempDir()
		childDir := t.TempDir()
		piSession := filepath.Join(t.TempDir(), linkedForkParentSessionID+".jsonl")
		header := `{"type":"session","cwd":"` + filepath.ToSlash(parentDir) + `"}` + "\n"
		if err := os.WriteFile(piSession, []byte(header), 0o644); err != nil {
			t.Fatal(err)
		}
		reachable := forkParentReachableWithTranscript("pi", piSession, parentDir, childDir, "", true, true, false, false)
		if !reachable {
			t.Fatal("pi fork parent not reachable by session file")
		}
		plan := decideSessionStart(linkedForkInput(now, "pi", piSession, parentDir, reachable))
		if plan.Verdict != sessionStartForkedWarm || plan.ForkParent != piSession {
			t.Fatalf("pi linked parent = (%q, fork %q, reason %q), want forked warm on %q", plan.Verdict, plan.ForkParent, plan.Reason, piSession)
		}
	})

	t.Run("codex and opencode linked parents stay degraded to fresh", func(t *testing.T) {
		parentDir := t.TempDir()
		childDir := t.TempDir()
		for _, provider := range []string{"codex", "opencode"} {
			task := Task{PriorForkParentSessionID: linkedForkParentSessionID, PriorForkParentWorkDir: parentDir}
			migrated := migrateClaudeForkParentTranscript(provider, true, nil, nil, &execenv.Environment{WorkDir: childDir}, task, taskLog)
			if migrated {
				t.Fatalf("%s: non-Claude migration reported true", provider)
			}
			reachable := forkParentReachableWithTranscript(provider, linkedForkParentSessionID, parentDir, childDir, "", true, false, false, migrated)
			if reachable {
				t.Fatalf("%s: cross-issue fork parent unexpectedly reachable", provider)
			}
			plan := decideSessionStart(linkedForkInput(now, provider, linkedForkParentSessionID, parentDir, reachable))
			if plan.Verdict != dshSessionStartFresh || !strings.Contains(plan.Reason, "parent session store not reachable") {
				t.Fatalf("%s degraded linked parent = (%q, %q), want fresh with unreachable parent", provider, plan.Verdict, plan.Reason)
			}
		}
	})
}
