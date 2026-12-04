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

// TestBuildPiArgsForkParent pins Pi's fork flags: --fork names the parent and
// --session-id the child, and neither travels with a resume's --session.
func TestBuildPiArgsForkParent(t *testing.T) {
	t.Parallel()

	forkArgs := buildPiArgsFor("pi", "", ExecOptions{ForkParent: "parent.jsonl", piForkSessionID: "child"}, slog.Default())
	if !containsPair(forkArgs, "--fork", "parent.jsonl") || !containsPair(forkArgs, "--session-id", "child") {
		t.Fatalf("fork args = %v, want --fork parent.jsonl --session-id child", forkArgs)
	}
	if slices.Contains(forkArgs, "--session") {
		t.Fatalf("fork args = %v must not resume as well", forkArgs)
	}

	resumeArgs := buildPiArgsFor("pi", "thread.jsonl", ExecOptions{ForkParent: "parent.jsonl"}, slog.Default())
	if !containsPair(resumeArgs, "--session", "thread.jsonl") || slices.Contains(resumeArgs, "--fork") {
		t.Fatalf("resume args = %v, want --session thread.jsonl without --fork", resumeArgs)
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
