package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

// A generation registering a profile runtime shares that runtime row with the
// main daemon, and its recover-orphans then fails the main daemon's tasks.
func TestAppendProfileRuntimes_GenerationLeavesOtherProvidersToMainDaemon(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"runtime_profiles":[
			{"id":"p-buddy","display_name":"Buddy","protocol_family":"codebuddy","command_name":"buddy"},
			{"id":"p-dsh","display_name":"Dsh","protocol_family":"dsh","command_name":"dsh-wrapper"}]}`)
	}))
	defer srv.Close()

	tool := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, generation, providers, exclude string
		want                                 []string
	}{
		{"generation", "7", "dsh", "", []string{"p-dsh"}},
		{"main daemon", "", "", "", []string{"p-buddy", "p-dsh"}},
		{"filtered main daemon", "", "dsh", "", []string{"p-buddy", "p-dsh"}},
		{"main generation excludes dsh profiles", "7", "", "dsh", []string{"p-buddy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MULTICA_DAEMON_PROVIDERS", tc.providers)
			t.Setenv("MULTICA_DAEMON_EXCLUDE_PROVIDERS", tc.exclude)
			d := &Daemon{
				client: NewClient(srv.URL),
				logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
				cfg: Config{
					Generation:              tc.generation,
					ProfileCommandOverrides: map[string]string{"p-buddy": tool, "p-dsh": tool},
				},
			}
			var runtimes, failed []map[string]string
			if _, err := d.appendProfileRuntimes(context.Background(), "ws", &runtimes, &failed, &protocol.RestartRegistration{}); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, rt := range runtimes {
				got = append(got, rt["profile_id"])
			}
			if !slices.Equal(got, tc.want) || len(failed) != 0 {
				t.Fatalf("registered %v (failed %v), want %v", got, failed, tc.want)
			}
		})
	}
}

// M-1310: MULTICA_DAEMON_EXCLUDE_PROVIDERS removes named providers from the
// startup probe and refresh paths while keeping every other provider.
func TestExcludeProvidersFilterMMX(t *testing.T) {
	t.Setenv("MULTICA_DAEMON_PROVIDERS", "")
	t.Setenv("MULTICA_DAEMON_EXCLUDE_PROVIDERS", "dsh")
	agents := map[string]AgentEntry{
		"claude": {Path: "/bin/claude"},
		"dsh":    {Path: "/bin/dsh"},
	}
	got, _, err := applyProviderFilterMMX(agents)
	if err != nil {
		t.Fatalf("applyProviderFilterMMX: %v", err)
	}
	if _, ok := got["dsh"]; ok {
		t.Fatalf("excluded provider dsh survived filter: %v", got)
	}
	if _, ok := got["claude"]; !ok || len(got) != 1 {
		t.Fatalf("filtered agents = %v, want only claude", got)
	}
	filtered := filterAgentsByProvidersAndExcludesMMX(agents, nil, []string{"dsh"})
	if _, ok := filtered["dsh"]; ok || len(filtered) != 1 {
		t.Fatalf("refresh-path filter kept excluded provider: %v", filtered)
	}
	if !skipProfileRuntimeMMX("7", "dsh") || skipProfileRuntimeMMX("7", "claude") {
		t.Fatal("skipProfileRuntimeMMX must skip excluded dsh profiles only")
	}
}
