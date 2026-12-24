package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/multica-ai/multica/server/internal/cli"
)

func TestIssueWakeupCLIShowsWhyTheAgentCannotBeRun(t *testing.T) {
	const why = "wakeup permission denied: the agent cannot be run: resume with rerun"
	for _, tc := range []struct{ name, body, want string }{
		{"server sentence", `{"code":"wakeup_agent_not_invocable","error":"` + why + `"}`, why},
		{"empty sentence keeps generic copy", `{"code":"wakeup_agent_not_invocable"}`, ""},
		{"other 403 keeps generic copy", `{"code":"other","error":"` + why + `"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			t.Setenv("MULTICA_SERVER_URL", srv.URL)
			t.Setenv("MULTICA_WORKSPACE_ID", "ws-1")
			t.Setenv("MULTICA_TOKEN", "test-token")
			cmd := newIssueWakeupCommand()
			cmd.SetArgs([]string{"create", "a57c0511-1ebc-471d-a314-438ca16cc75d", "--event", "task.completed", "--instruction", "inspect"})
			err := cmd.Execute()
			want := tc.want
			if want == "" {
				want = cli.FormatError(&cli.HTTPError{StatusCode: http.StatusForbidden}, false)
			}
			if got := cli.FormatError(explainWakeupRefusal(err), false); got != want {
				t.Fatalf("message=%q want=%q", got, want)
			}
		})
	}
}
