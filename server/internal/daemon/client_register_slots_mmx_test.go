package daemon

import "testing"

// M-1190: registration carries the daemon's execution slot count.
func TestStampRegisterBodyMMX(t *testing.T) {
	previous := registerSlotsMMX.Load()
	t.Cleanup(func() { registerSlotsMMX.Store(previous) })

	registerSlotsMMX.Store(0)
	if _, ok := stampRegisterBodyMMX(map[string]any{})["max_concurrent_tasks"]; ok {
		t.Fatal("unset slot count must not be sent")
	}
	registerSlotsMMX.Store(3)
	if got := stampRegisterBodyMMX(map[string]any{})["max_concurrent_tasks"]; got != int64(3) {
		t.Fatalf("max_concurrent_tasks = %v, want 3", got)
	}
}
