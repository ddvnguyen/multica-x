package agent

import (
	"context"
	"log/slog"
	"runtime"
	"testing"
	"time"
)

// TestDshLaunchArgsForBiliContext: --bili-context is the one custom_arg the
// dsh backend forwards to the bridge; every other flag stays dropped so an
// unknown flag cannot break the stdio protocol, near-miss spellings do not
// count, and an explicit =false (or any non-true value) means bili off.
func TestDshLaunchArgsForBiliContext(t *testing.T) {
	base := []string{"--profile", "multica", "--stdio"}
	cases := []struct {
		name       string
		customArgs []string
		wantBili   bool
	}{
		{"absent", nil, false},
		{"other flags only", []string{"--model", "x", "--verbose"}, false},
		{"present", []string{"--bili-context"}, true},
		{"present among others", []string{"--verbose", "--bili-context", "--model", "x"}, true},
		{"shell-quoted", []string{"'--bili-context'"}, true},
		{"equals true", []string{"--bili-context=true"}, true},
		{"equals false", []string{"--bili-context=false"}, false},
		{"equals garbage", []string{"--bili-context=yes"}, false},
		{"near miss", []string{"--bili-contextual"}, false},
		{"near miss equals", []string{"--bili-contextual=true"}, false},
		{"flag after another flag's slot", []string{"--model", "--bili-context"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dshLaunchArgsFor(ExecOptions{CustomArgs: tc.customArgs})
			want := base
			if tc.wantBili {
				want = append(append([]string(nil), base...), "--bili-context")
			}
			if len(got) != len(want) {
				t.Fatalf("dshLaunchArgsFor(%v) = %v, want %v", tc.customArgs, got, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("dshLaunchArgsFor(%v) = %v, want %v", tc.customArgs, got, want)
				}
			}
		})
	}
}

// TestDshBackendExecuteForwardsBiliContextArg: the flag must reach the
// bridge argv, not just the helper — the fake bridge exits 9 unless it sees
// exactly `--profile multica --stdio --bili-context`.
func TestDshBackendExecuteForwardsBiliContextArg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := writeDshFixture(t, `
if [ "$1" != "--profile" ] || [ "$2" != "multica" ] || [ "$3" != "--stdio" ] || [ "$4" != "--bili-context" ] || [ $# -ne 4 ]; then exit 9; fi
printf '%s\n' '{"v":1,"type":"ready","runtime":"dsh","plugin_version":"test","capabilities":{}}'
IFS= read -r command
printf '%s\n' '{"v":1,"type":"session","request_id":"task-bili","session_id":"session-bili","resumed":false}'
printf '%s\n' '{"v":1,"type":"text","request_id":"task-bili","content":"done"}'
printf '%s\n' '{"v":1,"type":"result","request_id":"task-bili","status":"completed","session_id":"session-bili","output":"done","resume_rejected":false}'
`)
	b, err := New("dsh", Config{ExecutablePath: bin, TaskID: "task-bili", Logger: slog.Default()})
	if err != nil {
		t.Fatal(err)
	}
	session, err := b.Execute(context.Background(), "say done", ExecOptions{
		Cwd: t.TempDir(), Timeout: 5 * time.Second,
		CustomArgs: []string{"--verbose", "--bili-context"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range session.Messages {
	}
	result := <-session.Result
	if result.Status != "completed" || result.SessionID != "session-bili" {
		t.Fatalf("bad result: %#v", result)
	}
}
