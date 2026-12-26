package daemon

import (
	"os"
	"strings"
	"time"
)

// DefaultRunLeaseSlice is the soft time slice a run gets before the
// harness issues a time-up notice and asks it to extend or finish.
const DefaultRunLeaseSlice = 30 * time.Minute

// DefaultRunLeaseGrace is how long a run has to answer the time-up notice
// with `multica task extend` before the harness stops it.
const DefaultRunLeaseGrace = 2 * time.Minute

// runLeaseDurations resolves the soft lease slice and grace durations from
// MULTICA_RUN_LEASE_SLICE / MULTICA_RUN_LEASE_GRACE (falling back to defaults
// when unset or invalid). Fork-owned (M-1192): keeps run-lease env config out
// of upstream config.go.
func runLeaseDurations() (slice, grace time.Duration) {
	slice = parseLeaseDurationEnv("MULTICA_RUN_LEASE_SLICE", DefaultRunLeaseSlice)
	grace = parseLeaseDurationEnv("MULTICA_RUN_LEASE_GRACE", DefaultRunLeaseGrace)
	return slice, grace
}

func parseLeaseDurationEnv(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return d
}
