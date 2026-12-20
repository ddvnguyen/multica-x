package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
)

// Rec 1 (M-1059): a linked parent/child fork runs in the child issue's own
// workdir, while Claude keeps sessions in a cwd-keyed projects directory. Copy
// the fork parent's transcript into this run's cwd project dir before the
// fork-parent reachability gate judges it. Same mechanics and safety rules as
// migrateWorktreeTranscript, without its continued-worktree condition: the
// parent belongs to another issue, not to a continued worktree.
//
// It reports whether this run's directory now holds a non-empty transcript for
// the fork parent. An existing non-empty destination is reused; an empty or
// non-regular one, a missing/empty source, an invalid session id or an
// unwritable destination reports false and leaves the strict gate in place.
func migrateClaudeForkParentTranscript(
	provider string,
	builtin bool,
	childEnv map[string]string,
	customArgs []string,
	env *execenv.Environment,
	task Task,
	taskLog *slog.Logger,
) bool {
	if provider != "claude" || !builtin || env == nil || taskLog == nil {
		return false
	}
	parentID := strings.TrimSpace(task.PriorForkParentSessionID)
	parentDir := strings.TrimSpace(task.PriorForkParentWorkDir)
	if parentID == "" || parentDir == "" || env.WorkDir == "" || sameExistingDir(parentDir, env.WorkDir) {
		return false
	}
	if parentID == "." || parentID == ".." || strings.ContainsAny(parentID, "/\\:\x00") {
		taskLog.Debug(provider + ": invalid fork parent session id for transcript migration")
		return false
	}
	store, ok := worktreeTranscriptStore(provider, builtin, childEnv, customArgs)
	if !ok {
		return false
	}
	parentConfigDir, err := store.configDir(parentDir)
	if err != nil {
		taskLog.Debug(provider+": cannot resolve fork parent transcript config directory", "error", err)
		return false
	}
	configDir, err := store.configDir(env.WorkDir)
	if err != nil {
		taskLog.Debug(provider+": cannot resolve transcript config directory", "error", err)
		return false
	}
	src := filepath.Join(parentConfigDir, "projects", encodeTranscriptCwd(parentDir), parentID+".jsonl")
	dstDir := filepath.Join(configDir, "projects", encodeTranscriptCwd(env.WorkDir))
	dst := filepath.Join(dstDir, parentID+".jsonl")
	if info, err := os.Stat(dst); err == nil {
		if info.Mode().IsRegular() && info.Size() > 0 {
			return true
		}
		taskLog.Debug(provider+": existing fork parent transcript is empty or not a regular file", "path", dst)
		return false
	}
	in, err := os.Open(src)
	if err != nil {
		taskLog.Debug(provider+": cannot read fork parent session transcript", "path", src, "error", err)
		return false
	}
	defer in.Close()
	if info, err := in.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		taskLog.Debug(provider+": fork parent session transcript is empty or unreadable", "path", src, "error", err)
		return false
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		taskLog.Debug(provider+": cannot create transcript directory", "path", dstDir, "error", err)
		return false
	}
	if err := copyFileAtomically(dst, in); err != nil {
		taskLog.Debug(provider+": cannot write migrated fork parent transcript", "path", dst, "error", err)
		return false
	}
	taskLog.Info(provider+": migrated fork parent session transcript into this run's cwd",
		"session_id", parentID,
		"prior_workdir", parentDir,
		"workdir", env.WorkDir,
	)
	return true
}

// forkParentReachable preserves the original signature for callers that have
// no migrated transcript to vouch for (upstream tests); production uses
// forkParentReachableWithTranscript with the migration verdict.
func forkParentReachable(provider, parentID, parentWorkDir, envWorkDir, codexHome string, sessionHomeReachable, refusesMissingSessionCwd, codexWorktreeResumeEligible bool) bool {
	return forkParentReachableWithTranscript(provider, parentID, parentWorkDir, envWorkDir, codexHome,
		sessionHomeReachable, refusesMissingSessionCwd, codexWorktreeResumeEligible, false)
}

// forkParentReachableWithTranscript judges a fork parent's session store on the
// parent's own facts (S3/M-669). A Claude linked fork parent's transcript is
// copied into this run's cwd project dir first, so transcriptMigrated vouches
// for that parent the same way it does for a continued-worktree resume. Codex
// additionally needs the parent's rollout in this task's CODEX_HOME.
func forkParentReachableWithTranscript(provider, parentID, parentWorkDir, envWorkDir, codexHome string, sessionHomeReachable, refusesMissingSessionCwd, codexWorktreeResumeEligible, transcriptMigrated bool) bool {
	if parentID == "" {
		return false
	}
	if !sessionStoreReachable(provider, parentID, parentWorkDir, envWorkDir,
		sessionHomeReachable, refusesMissingSessionCwd, codexWorktreeResumeEligible, transcriptMigrated) {
		return false
	}
	return provider != "codex" || codexHome == "" || execenv.CodexResumeRolloutPresent(codexHome, parentID)
}
