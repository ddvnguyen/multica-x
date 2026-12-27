package coworktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeEnv is a deterministic environment getter for FromEnv tests.
func fakeEnv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestFromEnv(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want Settings
	}{
		{"unset", "", Settings{Mode: ModeOff}},
		{"off", "off", Settings{Mode: ModeOff}},
		{"zero", "0", Settings{Mode: ModeOff}},
		{"false", "false", Settings{Mode: ModeOff}},
		{"auto", "auto", Settings{Mode: ModeAuto}},
		{"on", "on", Settings{Mode: ModeAuto}},
		{"true", "true", Settings{Mode: ModeAuto}},
		{"uppercase auto", "AUTO", Settings{Mode: ModeAuto}},
		{"typo falls back to off", "autoo", Settings{Mode: ModeOff}},
		{"relative path falls back to off", "some/rel/path", Settings{Mode: ModeOff}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := FromEnv(fakeEnv(map[string]string{EnvVar: tc.raw}))
			if got != tc.want {
				t.Fatalf("FromEnv(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestFromEnvAbsoluteBinaryPath(t *testing.T) {
	dir := t.TempDir()
	got := FromEnv(fakeEnv(map[string]string{EnvVar: filepath.Join(dir, "git-coworktree")}))
	if got.Mode != ModePath {
		t.Fatalf("Mode = %d, want ModePath", got.Mode)
	}
	if got.BinaryPath != filepath.Join(dir, "git-coworktree") {
		t.Fatalf("BinaryPath = %q, want %q", got.BinaryPath, filepath.Join(dir, "git-coworktree"))
	}
}

// recordingRunner captures the calls a Seam makes and returns canned results.
type recordingRunner struct {
	calls   []string
	dirSeen string
	out     []byte
	err     error
}

func (r *recordingRunner) fn() Runner {
	return func(ctx context.Context, bin, dir string, args []string, env []string) ([]byte, error) {
		r.dirSeen = dir
		r.calls = append(r.calls, bin+" "+strings.Join(args, " "))
		return r.out, r.err
	}
}

func TestSeamOffRunsStockOnly(t *testing.T) {
	runner := &recordingRunner{}
	seam := NewSeam(Settings{Mode: ModeOff}, runner.fn())
	stockRan := false
	result, err := seam.Add(context.Background(), "/repo", "/wt", []string{"-b", "x", "/wt", "HEAD"}, nil, func() error {
		stockRan = true
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultStock {
		t.Fatalf("result = %q, want %q", result, ResultStock)
	}
	if !stockRan {
		t.Fatal("stock did not run")
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner should not be called when off, got %v", runner.calls)
	}
}

func TestSeamMissingBinaryFallsBackToStock(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "no-such-binary")
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: missing}, (&recordingRunner{}).fn())
	stockRan := false
	result, err := seam.Add(context.Background(), "/repo", "/wt", nil, nil, func() error {
		stockRan = true
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultStock {
		t.Fatalf("result = %q, want %q", result, ResultStock)
	}
	if !stockRan {
		t.Fatal("stock did not run")
	}
}

func TestSeamNonExecutableBinaryFallsBackToStock(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "not-exec")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: path}, (&recordingRunner{}).fn())
	stockRan := false
	result, err := seam.Add(context.Background(), "/repo", "/wt", nil, nil, func() error {
		stockRan = true
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultStock {
		t.Fatalf("result = %q, want %q", result, ResultStock)
	}
	if !stockRan {
		t.Fatal("stock did not run")
	}
}

func TestSeamShimSuccessReturnsCow(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "#!/bin/sh\nexit 0\n")
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, (&recordingRunner{}).fn()).
		WithReflinkProbe(func(string) bool { return true })
	wtPath := filepath.Join(dir, "wt")
	result, err := seam.Add(context.Background(), dir, wtPath, []string{"-b", "x", wtPath, "HEAD"}, nil, func() error {
		t.Fatal("stock should not run when the shim succeeds")
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultCow {
		t.Fatalf("result = %q, want %q", result, ResultCow)
	}
}

func TestSeamNoReflinkFallsBackToStock(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "#!/bin/sh\nexit 0\n")
	runner := &recordingRunner{}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, runner.fn()).
		WithReflinkProbe(func(string) bool { return false })
	stockRan := false
	result, err := seam.Add(context.Background(), dir, filepath.Join(dir, "wt"), nil, nil, func() error {
		stockRan = true
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultStock || !stockRan || len(runner.calls) != 0 {
		t.Fatalf("no-reflink host should run stock only: result=%q stock=%v calls=%v", result, stockRan, runner.calls)
	}
}

func TestSeamShimFailureFallsBackToStockAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "#!/bin/sh\nexit 3\n")
	runner := &recordingRunner{err: errors.New("exit status 3")}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, runner.fn()).
		WithReflinkProbe(func(string) bool { return true })
	wtPath := filepath.Join(dir, "wt")
	stockRan := false
	result, err := seam.Add(context.Background(), dir, wtPath, []string{"-b", "x", wtPath, "HEAD"}, nil, func() error {
		stockRan = true
		return nil
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result != ResultStock {
		t.Fatalf("result = %q, want %q", result, ResultStock)
	}
	if !stockRan {
		t.Fatal("stock did not run after shim failure")
	}
	if len(runner.calls) != 1 {
		t.Fatalf("runner calls = %d, want 1", len(runner.calls))
	}
}

func TestSeamShimFailureAfterBranchCreationFallsBackToStock(t *testing.T) {
	root := t.TempDir()
	repo, wt := filepath.Join(root, "repo"), filepath.Join(root, "wt")
	git := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, out)
		}
		return nil
	}
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "commit", "-q", "--allow-empty", "-m", "base"}} {
		if err := git(args...); err != nil {
			t.Fatal(err)
		}
	}
	addArgs := []string{"-b", "agent/y", wt, "HEAD"}
	add := func() error { return git(append([]string{"-C", repo, "worktree", "add"}, addArgs...)...) }
	runner := func(context.Context, string, string, []string, []string) ([]byte, error) {
		if err := add(); err != nil {
			t.Fatal(err)
		}
		return []byte("hook failed"), errors.New("exit status 1")
	}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: writeFakeBinary(t, root, "#!/bin/sh\n")}, runner).
		WithReflinkProbe(func(string) bool { return true })
	result, err := seam.Add(context.Background(), repo, wt, addArgs, nil, add)
	if err != nil || result != ResultStock {
		t.Fatalf("Add = %q, %v; want stock success", result, err)
	}
}

func TestSeamCancelledProbeKeepsExistingBranch(t *testing.T) {
	root := t.TempDir()
	repo, wt := filepath.Join(root, "repo"), filepath.Join(root, "wt")
	for _, args := range [][]string{
		{"init", "-q", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "base"},
		{"-C", repo, "branch", "keep"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := &recordingRunner{err: context.Canceled}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: writeFakeBinary(t, root, "#!/bin/sh\n")}, runner.fn()).
		WithReflinkProbe(func(string) bool { return true })
	_, _ = seam.Add(ctx, repo, wt, []string{"-b", "keep", wt, "HEAD"}, nil, func() error { return ctx.Err() })
	if out, err := exec.Command("git", "-C", repo, "show-ref", "--verify", "refs/heads/keep").CombinedOutput(); err != nil {
		t.Fatalf("existing branch was deleted: %s", out)
	}
}

func TestSeamShimFailureAndStockFailurePropagates(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "#!/bin/sh\nexit 3\n")
	runner := &recordingRunner{err: errors.New("exit status 3")}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, runner.fn()).
		WithReflinkProbe(func(string) bool { return true })
	wtPath := filepath.Join(dir, "wt")
	stockErr := errors.New("stock refused")
	result, err := seam.Add(context.Background(), dir, wtPath, []string{"-b", "x", wtPath, "HEAD"}, nil, func() error {
		return stockErr
	})
	if err == nil {
		t.Fatal("expected combined error")
	}
	if !strings.Contains(err.Error(), "git-coworktree failed") {
		t.Fatalf("error = %v, want it to name the shim failure", err)
	}
	if !errors.Is(err, stockErr) {
		t.Fatalf("error = %v, want it to wrap the stock error", err)
	}
	if result != ResultStock {
		t.Fatalf("result = %q, want %q", result, ResultStock)
	}
}

func TestSeamRunnerReceivesGitRootAsDir(t *testing.T) {
	dir := t.TempDir()
	bin := writeFakeBinary(t, dir, "#!/bin/sh\nexit 0\n")
	runner := &recordingRunner{}
	seam := NewSeam(Settings{Mode: ModePath, BinaryPath: bin}, runner.fn()).
		WithReflinkProbe(func(string) bool { return true })
	wtPath := filepath.Join(dir, "wt")
	if _, err := seam.Add(context.Background(), dir, wtPath, []string{"-b", "x", wtPath, "HEAD"}, nil, func() error { return nil }); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if want := bin + " add -b x " + wtPath + " HEAD"; runner.calls[0] != want {
		t.Fatalf("shim args = %q, want %q", runner.calls[0], want)
	}
	if runner.dirSeen != dir {
		t.Fatalf("runner dir = %q, want git root %q", runner.dirSeen, dir)
	}
}

func TestGitEnvAddsSafeDirectoryAndNoPrompt(t *testing.T) {
	env := GitEnv([]string{"PATH=/usr/bin"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "GIT_TERMINAL_PROMPT=0") {
		t.Fatal("missing GIT_TERMINAL_PROMPT=0")
	}
	if !strings.Contains(joined, "GCM_INTERACTIVE=never") {
		t.Fatal("missing GCM_INTERACTIVE=never")
	}
	if !strings.Contains(joined, "safe.directory") {
		t.Fatal("missing safe.directory config")
	}
	if !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatal("parent env was dropped")
	}
}

func TestGitEnvPreservesExistingConfigCount(t *testing.T) {
	env := GitEnv([]string{"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=a", "GIT_CONFIG_VALUE_0=b", "GIT_CONFIG_KEY_1=c", "GIT_CONFIG_VALUE_1=d"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "GIT_CONFIG_COUNT=3") {
		t.Fatalf("config count not bumped: %s", joined)
	}
	if !strings.Contains(joined, "GIT_CONFIG_KEY_2=safe.directory") {
		t.Fatalf("safe.directory not at index 2: %s", joined)
	}
}

func writeFakeBinary(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "git-coworktree-fake")
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
