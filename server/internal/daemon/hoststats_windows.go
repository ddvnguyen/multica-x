//go:build windows

package daemon

// sampleHostStats is unsupported on Windows; host telemetry is not collected.
func sampleHostStats(workspaceRoot string) *hostStats {
	return nil
}
