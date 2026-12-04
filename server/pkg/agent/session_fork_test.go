package agent

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
)

// TestSessionForkSupported pins the harness list the daemon hands a fork
// parent to (S3/M-669). A wrong "yes" sends a flag the harness rejects and
// fails the run; a wrong "no" is a cold start, and the run row says so with
// `fresh (fork unsupported)`. Both directions are asserted for that reason.
func TestSessionForkSupported(t *testing.T) {
	supported := []string{"claude", "opencode", opencode2RuntimeID, "codex", "pi", "dsh"}
	for _, provider := range supported {
		if !SessionForkSupported(provider) {
			t.Errorf("SessionForkSupported(%q) = false, want true", provider)
		}
	}
	// omp shares the pi protocol family but `omp --help` has no --fork: it
	// has to degrade to fresh rather than receive a flag it would reject.
	unsupported := []string{"omp", "codebuddy", "antigravity", "freebuff", "hermes", ""}
	for _, provider := range unsupported {
		if SessionForkSupported(provider) {
			t.Errorf("SessionForkSupported(%q) = true, want false", provider)
		}
	}
}

// TestACPSessionForkSupported pins the ACP capability probe (S3/M-669). A
// runtime that does not advertise sessionCapabilities.fork gets session/new
// instead of a session/fork it would reject, and an unusable initialize
// response reads as "not supported" for the same reason.
func TestACPSessionForkSupported(t *testing.T) {
	cases := []struct {
		name   string
		result string
		want   bool
	}{
		{
			name:   "opencode 2 advertises fork",
			result: `{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"fork":{}}}}`,
			want:   true,
		},
		{
			name:   "fork beside close and resume",
			result: `{"agentCapabilities":{"sessionCapabilities":{"close":{},"fork":{},"resume":{}}}}`,
			want:   true,
		},
		{
			name:   "runtime without fork",
			result: `{"agentCapabilities":{"sessionCapabilities":{"close":{},"resume":{}}}}`,
			want:   false,
		},
		{
			name:   "runtime without session capabilities",
			result: `{"agentCapabilities":{"loadSession":true}}`,
			want:   false,
		},
		{
			name:   "empty initialize result",
			result: `{}`,
			want:   false,
		},
		{
			name:   "malformed initialize result",
			result: `{"agentCapabilities":`,
			want:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := acpSessionForkSupported(json.RawMessage(tc.result)); got != tc.want {
				t.Fatalf("acpSessionForkSupported = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBuildClaudeArgsForkParent pins the flags a warm new-thread fork turns
// into (S3/M-669): --fork-session only ever travels WITH the parent's
// --resume, and a resume of this thread's own session always wins over a
// fork, so the two can never both be sent.
func TestBuildClaudeArgsForkParent(t *testing.T) {
	t.Parallel()

	forkArgs := buildClaudeArgs(ExecOptions{ForkParent: "sess-parent"}, slog.Default())
	if !containsPair(forkArgs, "--resume", "sess-parent") || !slices.Contains(forkArgs, "--fork-session") {
		t.Fatalf("fork args = %v, want --resume sess-parent --fork-session", forkArgs)
	}

	resumeArgs := buildClaudeArgs(ExecOptions{ResumeSessionID: "sess-thread", ForkParent: "sess-parent"}, slog.Default())
	if !containsPair(resumeArgs, "--resume", "sess-thread") {
		t.Fatalf("resume args = %v, want --resume sess-thread", resumeArgs)
	}
	if slices.Contains(resumeArgs, "--fork-session") {
		t.Fatalf("resume args = %v must not fork as well", resumeArgs)
	}

	if plain := buildClaudeArgs(ExecOptions{}, slog.Default()); slices.Contains(plain, "--fork-session") {
		t.Fatalf("plain args = %v must not fork", plain)
	}
}

// TestBuildPiArgsForkParent pins the Pi fork flags (S3/M-669). Pi refuses
// `--fork` together with `--session`, so the child is named with --session-id
// and never carries the parent's path; a resumed run keeps --session and must
// not fork. Any of these wrong is either a CLI usage error (the run never
// starts) or a silent cold start that claims continuity it does not have.
func TestBuildPiArgsForkParent(t *testing.T) {
	t.Parallel()

	fork := buildPiArgsFor("pi", "", ExecOptions{ForkParent: "sess-parent", piForkSessionID: "fork-1"}, slog.Default())
	if !containsPair(fork, "--fork", "sess-parent") {
		t.Fatalf("fork args = %v, want --fork sess-parent", fork)
	}
	if !containsPair(fork, "--session-id", "fork-1") {
		t.Fatalf("fork args = %v, want --session-id fork-1", fork)
	}
	if slices.Contains(fork, "--session") {
		t.Fatalf("fork args = %v must not also --session (Pi rejects the pair)", fork)
	}

	resume := buildPiArgsFor("pi", "/sessions/fork-1.jsonl", ExecOptions{ResumeSessionID: "/sessions/fork-1.jsonl", ForkParent: "sess-parent"}, slog.Default())
	if !containsPair(resume, "--session", "/sessions/fork-1.jsonl") {
		t.Fatalf("resume args = %v, want --session /sessions/fork-1.jsonl", resume)
	}
	if slices.Contains(resume, "--fork") {
		t.Fatalf("resume args = %v must not fork as well", resume)
	}

	// omp shares the pi protocol family and has no --fork: the backend must
	// not hand it one even when a parent reaches ExecOptions.
	omp := buildPiArgsFor("omp", "", ExecOptions{ForkParent: "sess-parent", piForkSessionID: "fork-1"}, slog.Default())
	if slices.Contains(omp, "--fork") {
		t.Fatalf("omp args = %v must not fork", omp)
	}
}

// TestOpenCodeSessionArgs pins the OpenCode run session flags (S3/M-669):
// `--session <id> --fork` for a warm new-thread fork, `--session <id>` alone
// for a resume, and neither for a cold start.
func TestOpenCodeSessionArgs(t *testing.T) {
	t.Parallel()

	fork := opencodeSessionArgs(ExecOptions{ForkParent: "sess-parent"})
	if len(fork) != 3 || fork[0] != "--session" || fork[1] != "sess-parent" || fork[2] != "--fork" {
		t.Fatalf("fork args = %v, want [--session sess-parent --fork]", fork)
	}

	resume := opencodeSessionArgs(ExecOptions{ResumeSessionID: "sess-thread", ForkParent: "sess-parent"})
	if len(resume) != 2 || resume[0] != "--session" || resume[1] != "sess-thread" {
		t.Fatalf("resume args = %v, want [--session sess-thread] and no --fork", resume)
	}

	if plain := opencodeSessionArgs(ExecOptions{}); len(plain) != 0 {
		t.Fatalf("plain args = %v, want none", plain)
	}
}

// containsPair reports whether args holds flag immediately followed by value.
func containsPair(args []string, flag, value string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && args[i+1] == value {
			return true
		}
	}
	return false
}
