//go:build !windows

package daemon

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// sampleHostStats collects best-effort host telemetry for the workspace root.
// Returns nil on unsupported platforms or when nothing could be sampled.
func sampleHostStats(workspaceRoot string) *hostStats {
	if runtime.GOOS != "linux" {
		return nil
	}
	hs := &hostStats{SampledAt: time.Now()}
	if workspaceRoot != "" {
		var st syscall.Statfs_t
		if err := syscall.Statfs(workspaceRoot, &st); err == nil {
			free := float64(st.Bavail) * float64(st.Bsize) / (1024 * 1024 * 1024)
			hs.DiskFreeGB = &free
			// Mirror df's Use%: used counts blocks unavailable to unprivileged
			// processes (the root-reserved gap between Bfree and Bavail).
			if used, avail := float64(st.Blocks-st.Bfree), float64(st.Bavail); used+avail > 0 {
				pct := used / (used + avail) * 100
				hs.DiskUsedPct = &pct
			}
			hs.DiskMount = workspaceRoot
		}
	}
	// load1 from /proc/loadavg
	if f, err := os.Open("/proc/loadavg"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		if sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) > 0 {
				if v, err := strconv.ParseFloat(fields[0], 64); err == nil {
					hs.Load1 = &v
				}
			}
		}
	}
	// mem available from /proc/meminfo
	if f, err := os.Open("/proc/meminfo"); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "MemAvailable:") {
				fields := strings.Fields(line)
				if len(fields) >= 2 {
					if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
						gb := kb / (1024 * 1024)
						hs.MemAvailGB = &gb
					}
				}
				break
			}
		}
	}
	if hs.DiskFreeGB == nil && hs.Load1 == nil && hs.MemAvailGB == nil {
		return nil
	}
	return hs
}
