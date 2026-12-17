package daemon

import (
	"time"
)

// hostStats is a point-in-time host telemetry sample (M-832).
type hostStats struct {
	DiskFreeGB  *float64
	DiskUsedPct *float64
	DiskMount   string
	Load1       *float64
	MemAvailGB  *float64
	SampledAt   time.Time
}

// cachedHostStats returns a sample no older than ~30s.
func (d *Daemon) cachedHostStats() *hostStats {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.hostStats != nil && time.Since(d.hostStatsAt) < 30*time.Second {
		return d.hostStats
	}
	hs := sampleHostStats(d.cfg.WorkspacesRoot)
	d.hostStats = hs
	d.hostStatsAt = time.Now()
	return hs
}
