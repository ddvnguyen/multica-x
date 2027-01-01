package daemon

import (
	"fmt"
	"os"
	"slices"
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
		return filterAgentsByProvidersAndExcludesMMX(
			orig(),
			parseProviderFilter(os.Getenv("MULTICA_DAEMON_PROVIDERS")),
			parseProviderFilter(os.Getenv("MULTICA_DAEMON_EXCLUDE_PROVIDERS")),
		)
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

// applyProviderFilterMMX applies MULTICA_DAEMON_PROVIDERS to a probed
// agent map for daemon startup: no filter = unchanged; a filter that
// matches nothing is a hard error (a split daemon registering zero
// runtimes must fail loudly, not silently).
func applyProviderFilterMMX(agents map[string]AgentEntry) (map[string]AgentEntry, []string, error) {
	providers := parseProviderFilter(os.Getenv("MULTICA_DAEMON_PROVIDERS"))
	excludes := parseProviderFilter(os.Getenv("MULTICA_DAEMON_EXCLUDE_PROVIDERS"))
	if len(providers) == 0 && len(excludes) == 0 {
		return agents, providers, nil
	}
	filtered := filterAgentsByProvidersAndExcludesMMX(agents, providers, excludes)
	if len(providers) > 0 && len(filtered) == 0 {
		return filtered, providers, fmt.Errorf("MULTICA_DAEMON_PROVIDERS=%v matched no installed agent CLI", providers)
	}
	return filtered, providers, nil
}

// filterAgentsByProvidersAndExcludesMMX applies MULTICA_DAEMON_PROVIDERS
// (include) first and then MULTICA_DAEMON_EXCLUDE_PROVIDERS (exclude), so
// the ddv-server main generation can keep every provider except dsh without
// enumerating them, including custom profiles discovered later.
func filterAgentsByProvidersAndExcludesMMX(agents map[string]AgentEntry, providers, excludes []string) map[string]AgentEntry {
	out := filterAgentsByProviders(agents, providers)
	if len(excludes) == 0 {
		return out
	}
	drop := make(map[string]bool, len(excludes))
	for _, p := range excludes {
		drop[p] = true
	}
	filtered := make(map[string]AgentEntry, len(out))
	for name, entry := range out {
		if !drop[name] {
			filtered[name] = entry
		}
	}
	return filtered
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

// skipProfileRuntimeMMX reports whether a generational daemon must leave a
// custom runtime profile to the main daemon. MULTICA_DAEMON_PROVIDERS only
// filtered built-in CLIs, so every generation also registered the workspace's
// custom profiles. All daemons on a host share one daemon_id, so those were the
// same runtime rows the main daemon serves, and a new generation's
// recover-orphans failed the main daemon's in-flight tasks on them: the main
// daemon is not the generation's predecessor, so it is never reported alive.
// Daemons without a generation or without a filter register every profile.
func skipProfileRuntimeMMX(generation, runtimeType string) bool {
	if generation == "" {
		return false
	}
	excludes := parseProviderFilter(os.Getenv("MULTICA_DAEMON_EXCLUDE_PROVIDERS"))
	if len(excludes) > 0 && slices.Contains(excludes, runtimeType) {
		return true
	}
	providers := parseProviderFilter(os.Getenv("MULTICA_DAEMON_PROVIDERS"))
	return len(providers) > 0 && !slices.Contains(providers, runtimeType)
}
