package daemon

import (
	"sort"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// freebuffDesktopDiscoveryEnv copies the run's Freebuff Desktop account knobs
// onto the model-discovery command. The wrapper's `--list-models --json`
// enumerates ONE account — the one FREEBUFF_DESKTOP_URL points at — while the
// bare command would enumerate whichever desktop happens to be the default on
// this host. Carrying the run's env is what makes the stale-model guard check
// the catalog the run will actually launch against (M-634).
//
// These travel on agent.Command.Env, never through os.Setenv: the daemon's
// process env is shared by every concurrent task, and Command.cacheKey folds
// Env into the discovery key so two desktops keep separate catalogs. Keys are
// sorted so repeated runs with the same account share one cache entry.
// FREEBUFF_DESKTOP_SCOPE is excluded: it is per-task transcript identity, not
// account selection, and would fragment the cache on every run.
func freebuffDesktopDiscoveryEnv(runEnv map[string]string, cmd agent.Command) agent.Command {
	keys := make([]string, 0, 3)
	for key := range runEnv {
		switch key {
		case "FREEBUFF_DESKTOP_URL", "FREEBUFF_DESKTOP_CREDENTIAL_REF", freebuffDesktopLaunchIDEnv:
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		cmd = cmd.WithEnv(key + "=" + runEnv[key])
	}
	return cmd
}
