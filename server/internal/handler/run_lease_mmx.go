package handler

import (
	"log/slog"
	"time"
)

const (
	// RunLeaseSliceMetadataKey holds the daemon's effective run-lease slice
	// duration on a runtime row, as a Go duration string (e.g. "30m0s").
	// The version-parity gate (scripts/daemon-parity.mjs) reads it to compare
	// lease configuration across hosts. Older daemons send none.
	RunLeaseSliceMetadataKey = "run_lease_slice"
	// RunLeaseGraceMetadataKey holds the daemon's effective run-lease grace
	// duration on a runtime row, as a Go duration string (e.g. "10m0s").
	RunLeaseGraceMetadataKey = "run_lease_grace"
)

// stampRunLeaseMMX records the daemon's advertised run-lease configuration on a
// runtime row's metadata (M-1291). Values are stored exactly as the daemon sent
// them, after validating that each parses as a Go duration. An empty value (older
// daemon) or an unparseable value is skipped and never fails registration; the
// row simply lacks the key, which the parity gate reports as lease drift.
func stampRunLeaseMMX(metadata map[string]any, slice, grace string) {
	if slice != "" {
		if _, err := time.ParseDuration(slice); err == nil {
			metadata[RunLeaseSliceMetadataKey] = slice
		} else {
			slog.Warn("daemon reported unparseable run_lease_slice; skipping metadata stamp",
				"value", slice, "error", err)
		}
	}
	if grace != "" {
		if _, err := time.ParseDuration(grace); err == nil {
			metadata[RunLeaseGraceMetadataKey] = grace
		} else {
			slog.Warn("daemon reported unparseable run_lease_grace; skipping metadata stamp",
				"value", grace, "error", err)
		}
	}
}
