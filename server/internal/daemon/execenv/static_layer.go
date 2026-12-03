package execenv

// S4 (M-668): the shared static prompt layer.
//
// The runtime brief mixes two kinds of text: rules that are the same for every
// task on this machine (the header, the background-task contract, the
// always-use-CLI rule) and text that changes per agent, per issue or per run
// (identity, repositories, project, workflow, trigger). Only the first kind can
// be a provider prompt-cache prefix shared by two sessions in different
// workdirs — a byte difference anywhere before the end of a block invalidates
// the cache for everything after it.
//
// So the context-free sections move out of CLAUDE.md into one file written per
// task env root, passed to Claude Code with --append-system-prompt-file and
// paired with --exclude-dynamic-system-prompt-sections (Claude Code's own cwd /
// git-status banner would otherwise differ between two workdirs and break the
// same prefix). What stays in CLAUDE.md is the per-task remainder, so a
// subagent (which does not inherit the appended system prompt) still reads the
// agent identity and the workflow it needs to finish the run.
//
// The layer is byte-identical by construction: BuildStaticLayer takes only the
// desktop flag, never the task context. TestStaticLayerIsContextFree is the
// guard — if a future section writer needs a per-task value, this split is no
// longer valid for it.
//
// Off switch: MULTICA_CLAUDE_STATIC_LAYER=off restores the pre-S4 brief (every
// section back in CLAUDE.md, no CLI flags). Reversal costs no migration.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/initctx"
)

// staticLayerEnv is the daemon off-switch for the S4 split.
const staticLayerEnv = "MULTICA_CLAUDE_STATIC_LAYER"

// staticLayerFile is the file name under the task env root. It lives outside
// the workdir so it never appears in the user's checkout or a worktree's git
// status.
const staticLayerFile = "runtime-static-layer.md"

// StaticLayerProvider reports whether a provider gets the L1 split. Claude Code
// is the only backend with both flags verified (M-668); every other runtime
// keeps its existing single-file brief.
func StaticLayerProvider(provider string) bool {
	return provider == "claude"
}

// StaticLayerDisabled reports whether the operator turned the split off.
func StaticLayerDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(staticLayerEnv))) {
	case "off", "0", "false", "disabled", "no":
		return true
	default:
		return false
	}
}

// BuildStaticLayer renders L1: the sections that are byte-identical for every
// task on this machine. It deliberately takes no task context — that is what
// makes two sessions in different workdirs share a cache prefix.
func BuildStaticLayer(desktop bool) string {
	var b strings.Builder
	writeHeader(&b, desktop)
	// Only Claude Code gets the layer (see StaticLayerProvider), so the
	// provider-specific task-safety branch cannot fire here.
	writeBackgroundTaskSafetySlim(&b, "claude")
	writeAlwaysUseCLI(&b)
	return b.String()
}

// StaticLayerSHA256 fingerprints the rendered layer, so a run row can prove two
// sessions were handed the same prefix without a provider key.
func StaticLayerSHA256(desktop bool) string {
	return initctx.Hash(BuildStaticLayer(desktop))
}

// StaticLayerPath is where the layer for a task env root is written.
func StaticLayerPath(rootDir string) string {
	if rootDir == "" {
		return ""
	}
	return filepath.Join(rootDir, staticLayerFile)
}

// WriteStaticLayer writes the layer under the task env root and returns its
// path. An empty rootDir means there is no daemon-owned directory to write to
// (a legacy reuse path), so the caller keeps the single-file brief.
func WriteStaticLayer(rootDir string, desktop bool) (string, error) {
	path := StaticLayerPath(rootDir)
	if path == "" {
		return "", nil
	}
	if err := os.WriteFile(path, []byte(BuildStaticLayer(desktop)), 0o644); err != nil {
		return "", fmt.Errorf("write static layer: %w", err)
	}
	return path, nil
}
