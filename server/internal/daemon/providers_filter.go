package daemon

import (
	"os"
	"strings"
)

// init wraps CLI discovery with the MULTICA_DAEMON_PROVIDERS filter so
// every probe caller (startup load AND the periodic refresh in
// agents_refresh.go, which this fork keeps byte-identical to upstream)
// sees the same restricted provider set. Tests that stub probeAgentCLIs
// replace the whole var and bypass the wrapper, which is fine: the env
// filter is unset there.
func init() {
	orig := probeAgentCLIs
	probeAgentCLIs = func() map[string]AgentEntry {
		return filterAgentsByProviders(orig(), parseProviderFilter(os.Getenv("MULTICA_DAEMON_PROVIDERS")))
	}
}

// parseProviderFilter parses a MULTICA_DAEMON_PROVIDERS value: a
// comma-separated provider list ("dsh", "dsh,claude"). Empty entries are
// dropped; an empty result means "no filter" (advertise every probed
// provider, the historical behaviour).
func parseProviderFilter(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// filterAgentsByProviders restricts a probed agent map to the named
// providers. A nil/empty filter returns the map unchanged. The input is
// never mutated; a filtered copy is returned.
func filterAgentsByProviders(agents map[string]AgentEntry, providers []string) map[string]AgentEntry {
	if len(providers) == 0 {
		return agents
	}
	want := make(map[string]bool, len(providers))
	for _, p := range providers {
		want[p] = true
	}
	out := make(map[string]AgentEntry, len(agents))
	for name, entry := range agents {
		if want[name] {
			out[name] = entry
		}
	}
	return out
}
