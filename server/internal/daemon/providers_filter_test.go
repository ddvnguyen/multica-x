package daemon

import (
	"reflect"
	"testing"
)

func TestParseProviderFilter(t *testing.T) {
	cases := map[string][]string{
		"":                nil,
		"dsh":             {"dsh"},
		"dsh,claude":      {"dsh", "claude"},
		" dsh , claude ,": {"dsh", "claude"},
	}
	for raw, want := range cases {
		if got := parseProviderFilter(raw); !reflect.DeepEqual(got, want) {
			t.Fatalf("parseProviderFilter(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestFilterAgentsByProviders(t *testing.T) {
	agents := map[string]AgentEntry{
		"dsh":    {Path: "/bin/dsh"},
		"claude": {Path: "/bin/claude"},
	}
	// No filter: unchanged (same map returned).
	if got := filterAgentsByProviders(agents, nil); len(got) != 2 {
		t.Fatalf("no filter: got %d entries, want 2", len(got))
	}
	// dsh-only generational daemon.
	got := filterAgentsByProviders(agents, []string{"dsh"})
	if len(got) != 1 || got["dsh"].Path != "/bin/dsh" {
		t.Fatalf("dsh filter: got %v, want only dsh", got)
	}
	// Input not mutated.
	if len(agents) != 2 {
		t.Fatalf("input mutated: %v", agents)
	}
	// Unknown provider filters everything out (LoadConfig turns that
	// into a hard error rather than a silent no-agent daemon).
	if got := filterAgentsByProviders(agents, []string{"nope"}); len(got) != 0 {
		t.Fatalf("unknown provider: got %v, want empty", got)
	}
}
