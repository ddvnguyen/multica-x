//go:build !windows

package daemon

import (
	"runtime"
	"testing"
)

func TestSampleHostStatsDiskUsedPct(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("host disk telemetry is Linux-only")
	}
	hs := sampleHostStats(".")
	if hs == nil {
		t.Fatal("expected a host stats sample")
	}
	if hs.DiskUsedPct == nil {
		t.Fatal("disk used percentage was not sampled")
	}
	if *hs.DiskUsedPct < 0 || *hs.DiskUsedPct > 100 {
		t.Errorf("disk used percentage = %v, want within 0..100", *hs.DiskUsedPct)
	}
	if hs.DiskFreeGB == nil || hs.DiskMount == "" {
		t.Errorf("free bytes and mount must accompany the percentage: %+v", hs)
	}
}
