package agent

// M-684 S2: the resolved session policy's auto-compact trigger reaches Codex
// as `-c model_auto_compact_token_limit`, and nothing is appended when the
// policy asks for the provider's own default.

import (
	"log/slog"
	"reflect"
	"strings"
	"testing"
)

func TestBuildCodexArgsAutoCompactFromPolicy(t *testing.T) {
	t.Parallel()

	args := buildCodexArgs(ExecOptions{AutoCompactTokens: 150000}, slog.Default())
	if len(args) < 2 {
		t.Fatalf("args = %v", args)
	}
	tail := args[len(args)-2:]
	want := []string{"-c", "model_auto_compact_token_limit=150000"}
	if !reflect.DeepEqual(tail, want) {
		t.Fatalf("auto-compact args = %v, want %v (full %v)", tail, want, args)
	}

	// Zero means "no resolved setting": an older server's claim, or a policy
	// that asked for the provider default. Codex must then keep its own
	// default rather than be pinned to whatever the daemon happens to think.
	args = buildCodexArgs(ExecOptions{}, slog.Default())
	for _, arg := range args {
		if strings.Contains(arg, "model_auto_compact_token_limit") {
			t.Fatalf("unset policy appended %q (full %v)", arg, args)
		}
	}
}

func TestBuildCodexArgsAutoCompactWinsOverCustomArgs(t *testing.T) {
	t.Parallel()

	// Codex applies the last `-c` for a key, so the typed setting is appended
	// after custom_args. A stray custom_args entry must not silently defeat the
	// value the operator set through the settings contract.
	args := buildCodexArgs(ExecOptions{
		AutoCompactTokens: 150000,
		CustomArgs:        []string{"-c", "model_auto_compact_token_limit=9999"},
	}, slog.Default())
	last := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-c" && strings.HasPrefix(args[i+1], "model_auto_compact_token_limit=") {
			last = args[i+1]
		}
	}
	if want := "model_auto_compact_token_limit=150000"; last != want {
		t.Fatalf("effective auto-compact = %q, want %q (full %v)", last, want, args)
	}
}
