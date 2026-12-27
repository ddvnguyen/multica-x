// Package coworktree is the git-coworktree seam: when MULTICA_COWORKTREE
// enables it, the daemon's two "git worktree add" paths create checkouts with
// the git-coworktree subcommand shim instead. The shim materialises the
// working tree with reflink clones, so sibling checkouts of one repository
// share their file extents instead of each holding a full copy — on a
// reflink-capable filesystem (XFS, Btrfs) a task checkout costs kilobytes
// where a stock worktree costs a whole tree.
//
// The seam replaces ONLY checkout creation. Removal stays stock
// ("git worktree remove --force"), because the shim writes ordinary git
// worktree registrations that stock git lists, prunes and removes without
// special cases. Everything here fails safe: a flag that is unset, a binary
// that is missing, a filesystem without reflink support, or a shim that
// refuses all fall back to stock git, which always works.
//
// Both daemon checkout paths share this package — the repo-cache path
// (server workspaces, repocache) and the local-directory path (execenv) — so
// the two can never drift apart.
package coworktree

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EnvVar is the daemon switch. Values, resolved once at daemon start:
//
//	off (default, or unset)  stock "git worktree add" everywhere
//	auto                     use the shim when it is on PATH and the target
//	                         filesystem supports reflink clones; else stock
//	<absolute path>          use the shim at exactly this path, subject to
//	                         the same checks; any failure falls back to stock
//
// Any other value is a misconfiguration and behaves like off: the seam is
// opt-in, and a typo must never turn it on.
const EnvVar = "MULTICA_COWORKTREE"

// BinaryName is the shim's executable name. It is a git subcommand shim
// ("git-coworktree add ..."), not a git wrapper: it does not accept "-C" and
// reads its repository from the working directory, so the seam runs it with
// the checkout's git root as cwd.
const BinaryName = "git-coworktree"

// Mode is the flag state.
type Mode int

const (
	ModeOff Mode = iota
	ModeAuto
	ModePath
)

// Settings is the resolved seam configuration. LoadConfig produces it once
// from the environment; the daemon carries it from there.
type Settings struct {
	Mode       Mode
	BinaryPath string // ModePath only
}

// FromEnv resolves Settings from an environment getter.
func FromEnv(getenv func(string) string) Settings {
	raw := strings.ToLower(strings.TrimSpace(getenv(EnvVar)))
	switch raw {
	case "", "off", "0", "false":
		return Settings{Mode: ModeOff}
	case "auto", "on", "1", "true":
		return Settings{Mode: ModeAuto}
	}
	if p := strings.TrimSpace(getenv(EnvVar)); filepath.IsAbs(p) {
		return Settings{Mode: ModePath, BinaryPath: p}
	}
	return Settings{Mode: ModeOff}
}

// Runner runs one shim invocation: the binary in dir with args. dir is the
// repository the checkout is created from (the shim has no -C); env is the
// parent environment the invocation inherits. Tests inject fakes; DefaultRunner
// executes the real thing.
type Runner func(ctx context.Context, bin, dir string, args []string, env []string) ([]byte, error)

// ReflinkProbe reports whether dir can host reflink clones. Production uses
// the platform FICLONE probe; tests inject a deterministic result so the
// seam routing is independent of the CI runner filesystem.
type ReflinkProbe func(dir string) bool

// DefaultRunner executes the shim with the daemon's git environment.
func DefaultRunner(ctx context.Context, bin, dir string, args []string, env []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, runnerTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return out, fmt.Errorf("git-coworktree timed out after %s: %w", runnerTimeout, ctx.Err())
	}
	return out, err
}

// runnerTimeout bounds one shim invocation. The daemon's own repo-cache git
// timeout is 10 minutes; a worktree add is far shorter, but the bound must
// not be tighter than the stock path it replaces.
const runnerTimeout = 10 * time.Minute

// GitEnv returns the environment the daemon's other git subprocesses use: the
// parent environment (credential helpers need it), no TTY prompting, and
// safe.directory=* so a shim run from the daemon's working directory never
// trips git's ownership guard. The index-based GIT_CONFIG_* append is the same
// shape the repo cache uses.
func GitEnv(parent []string) []string {
	base := parent
	if base == nil {
		base = os.Environ()
	}
	existing := 0
	for _, e := range base {
		if strings.HasPrefix(e, "GIT_CONFIG_COUNT=") {
			if n, err := strconv.Atoi(strings.TrimPrefix(e, "GIT_CONFIG_COUNT=")); err == nil {
				existing = n
			}
		}
	}
	idx := strconv.Itoa(existing)
	return append(base,
		"GIT_TERMINAL_PROMPT=0",
		"GCM_INTERACTIVE=never",
		"GIT_CONFIG_COUNT="+strconv.Itoa(existing+1),
		"GIT_CONFIG_KEY_"+idx+"=safe.directory",
		"GIT_CONFIG_VALUE_"+idx+"=*",
	)
}

// Seam decides how each worktree add runs and executes it, always with a
// working stock fallback. One Seam per daemon; safe for concurrent use.
type Seam struct {
	settings Settings
	runner   Runner
	probe    ReflinkProbe
	// sameDevice reports whether two paths share a filesystem.
	sameDevice func(a, b string) bool

	binOnce sync.Once
	binPath string
	binErr  error

	reflinkOnce sync.Map // checkout parent dir -> bool
}

// NewSeam builds a Seam. runner nil means DefaultRunner.
func NewSeam(settings Settings, runner Runner) *Seam {
	if runner == nil {
		runner = DefaultRunner
	}
	return &Seam{settings: settings, runner: runner, probe: probeReflink, sameDevice: sameDevice}
}

// WithReflinkProbe overrides the capability probe. Tests use it to exercise
// shim routing on any filesystem, including CI runners whose temp dirs do not
// support reflink clones. A nil probe keeps the platform default.
func (s *Seam) WithReflinkProbe(probe ReflinkProbe) *Seam {
	if probe != nil {
		s.probe = probe
	}
	return s
}

// OffSeam is the stock-only seam the zero value and every flag-off daemon
// use: Add is exactly the stock command.
func OffSeam() *Seam { return NewSeam(Settings{Mode: ModeOff}, nil) }

// Enabled reports whether the flag allows the seam to consider the shim at
// all. Add re-checks everything anyway; this is for logging and diagnostics.
func (s *Seam) Enabled() bool { return s.settings.Mode != ModeOff }

// Result names which path actually created the checkout, for the daemon log.
type Result string

const (
	// ResultStock means "git worktree add" ran.
	ResultStock Result = "stock"
	// ResultCow means the git-coworktree shim ran.
	ResultCow Result = "cow"
)

// Add creates one worktree. addArgs is the argument list AFTER "worktree
// add" of the stock command — e.g. {"-b", "agent/x", path, "HEAD"} — and the
// shim receives "add" followed by the identical arguments. The stock
// path runs "git -C <gitRoot> worktree add <addArgs...>" via stock.
//
// The shim is tried only when the flag allows it, the binary resolves, and
// the filesystem supports reflink clones. On any shim failure the checkout
// is cleaned of whatever the shim left behind and stock runs in its place,
// so Add's error contract is exactly stock's.
func (s *Seam) Add(ctx context.Context, gitRoot, worktreePath string, addArgs []string, env []string, stock func() error) (Result, error) {
	if s.settings.Mode == ModeOff {
		return ResultStock, stock()
	}
	bin, why := s.resolve()
	if why != "" {
		return ResultStock, stock()
	}
	if !s.reflinkOK(worktreePath) {
		return ResultStock, stock()
	}
	dir, donated := s.donorFor(gitRoot, worktreePath, addArgs)
	if !donated {
		dir = gitRoot
	}
	branch := newBranch(ctx, gitRoot, addArgs, env)
	out, err := s.runner(ctx, bin, dir, append([]string{"add"}, addArgs...), GitEnv(env))
	if err == nil && donated {
		if cfgErr := resetWorktreeConfig(gitRoot, worktreePath); cfgErr != nil {
			err, out = cfgErr, []byte(cfgErr.Error())
		}
	}
	if err == nil {
		return ResultCow, nil
	}
	// A failed shim run may have left a partial tree and a registration.
	// Stock add would then fail with "already exists", masking the real
	// problem, so remove what the shim provably left — a path whose .git
	// points at another repository belongs to someone else and is kept.
	slog.Warn("git-coworktree failed, using git worktree add", "path", worktreePath, "error", err, "output", strings.TrimSpace(string(out)))
	// Cleanup must run even when the failure was ctx being cancelled.
	cleanup := context.WithoutCancel(ctx)
	removePartialCheckout(commonDir(cleanup, gitRoot, env), worktreePath)
	if branch != "" && branchExists(cleanup, gitRoot, branch, env) {
		// The shim created it, and stock "add -b" refuses an existing branch.
		if out, err := gitIn(cleanup, gitRoot, env, "branch", "-D", branch); err != nil {
			slog.Warn("delete branch left by git-coworktree", "branch", branch, "error", err, "output", strings.TrimSpace(string(out)))
		}
	}
	if stockErr := stock(); stockErr != nil {
		return ResultStock, fmt.Errorf("git-coworktree failed (%v), and git worktree add failed too: %w",
			strings.TrimSpace(string(out)), stockErr)
	}
	return ResultStock, nil
}

// newBranch returns the branch "-b" asks the add to create, or "" when there
// is none or it is not known to be absent: only a branch this call creates
// may be deleted.
func newBranch(ctx context.Context, gitRoot string, addArgs []string, env []string) string {
	i := slices.Index(addArgs, "-b")
	if i < 0 || i+1 >= len(addArgs) || !branchAbsent(ctx, gitRoot, addArgs[i+1], env) {
		return ""
	}
	return addArgs[i+1]
}

func branchExists(ctx context.Context, gitRoot, branch string, env []string) bool {
	_, err := gitIn(ctx, gitRoot, env, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// branchAbsent is true only when show-ref says so (exit status 1). A cancelled
// or unrunnable probe proves nothing, and deleting on it could drop commits.
func branchAbsent(ctx context.Context, gitRoot, branch string, env []string) bool {
	_, err := gitIn(ctx, gitRoot, env, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}

func gitIn(ctx context.Context, gitRoot string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", gitRoot}, args...)...)
	cmd.Env = GitEnv(env)
	return cmd.CombinedOutput()
}

// resolve finds the binary for this Seam's mode, memoising PATH lookups.
// Returns the path, or "" with the reason the shim cannot be used.
func (s *Seam) resolve() (string, string) {
	switch s.settings.Mode {
	case ModePath:
		if s.settings.BinaryPath == "" {
			return "", "no pinned binary path"
		}
		info, err := os.Stat(s.settings.BinaryPath)
		if err != nil {
			return "", fmt.Sprintf("pinned binary %s: %v", s.settings.BinaryPath, err)
		}
		if info.IsDir() || info.Mode()&0o111 == 0 {
			return "", fmt.Sprintf("pinned binary %s is not executable", s.settings.BinaryPath)
		}
		return s.settings.BinaryPath, ""
	case ModeAuto:
		s.binOnce.Do(func() { s.binPath, s.binErr = exec.LookPath(BinaryName) })
		if s.binErr != nil {
			return "", fmt.Sprintf("%s is not on PATH: %v", BinaryName, s.binErr)
		}
		return s.binPath, ""
	default:
		return "", "seam is off"
	}
}

// reflinkOK reports whether the checkout can be reflink-cloned, probed once
// per checkout parent directory. A probe that cannot run (no reflink support,
// cross-device) reports false and keeps the seam on stock; that is the safe
// direction — stock always works.
//
// The probe writes into the checkout's parent directory, the filesystem the
// checkout tree will actually land on. Every sibling checkout of one repo
// shares that parent, so one probe serves all of them.
func (s *Seam) reflinkOK(worktreePath string) bool {
	parent := filepath.Dir(worktreePath)
	if v, ok := s.reflinkOnce.Load(parent); ok {
		return v.(bool)
	}
	probe := s.probe
	if probe == nil {
		probe = probeReflink
	}
	ok := probe(parent)
	s.reflinkOnce.Store(parent, ok)
	return ok
}

// commonDir returns the repository directory that holds gitRoot's worktree
// registrations: gitRoot itself when bare, its .git otherwise.
func commonDir(ctx context.Context, gitRoot string, env []string) string {
	out, err := gitIn(ctx, gitRoot, env, "rev-parse", "--git-common-dir")
	if err != nil {
		return gitRoot
	}
	return resolveUnder(gitRoot, strings.TrimSpace(string(out)))
}

// removePartialCheckout removes a failed shim attempt's leftovers: the
// checkout directory when its registration proves it belongs to this repo,
// and that registration. Mirrors repocache.removePartialWorktree.
func removePartialCheckout(gitDir, worktreePath string) {
	adminDir, ok := worktreeAdminDir(worktreePath)
	if !ok {
		// No registration file: the shim may still have written plain files.
		// A .git *directory* means a real repository; keep it.
		if info, err := os.Stat(filepath.Join(worktreePath, ".git")); err == nil && info.IsDir() {
			return
		}
		_ = os.RemoveAll(worktreePath)
		return
	}
	if samePath(filepath.Dir(adminDir), filepath.Join(gitDir, "worktrees")) {
		if owner, ok := worktreeRegistrationOwner(adminDir); ok && samePath(owner, worktreePath) {
			_ = os.RemoveAll(worktreePath)
			_ = os.RemoveAll(adminDir)
		}
	}
}

// worktreeAdminDir returns the registration a linked worktree's .git file
// points at.
func worktreeAdminDir(worktreePath string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(worktreePath, ".git"))
	if err != nil {
		return "", false
	}
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	return resolveUnder(worktreePath, strings.TrimSpace(gitdir)), true
}

// worktreeRegistrationOwner returns the checkout a worktree registration
// admin dir belongs to.
func worktreeRegistrationOwner(adminDir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(adminDir, "gitdir"))
	if err != nil {
		return "", false
	}
	return filepath.Dir(resolveUnder(adminDir, strings.TrimSpace(string(data)))), true
}

func resolveUnder(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, path)
}

func samePath(a, b string) bool {
	canonical := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return filepath.Clean(path)
	}
	return canonical(a) == canonical(b)
}
