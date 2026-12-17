package issuestatus

import (
	"encoding/json"
	"slices"
)

// BarrierClosingStatusesKey is the workspace.settings key listing extra status
// keys that close stage barriers (M-1007). Absent or empty means the baseline
// rule only: done/cancelled and the done/closed categories.
const BarrierClosingStatusesKey = "barrier_closing_statuses"

// BarrierClosingStatuses parses the workspace settings JSON for the extra
// stage-barrier-closing status keys. A malformed or non-array value reads as
// unset — the same tolerance the SQL predicate's jsonb_typeof guard gives.
func BarrierClosingStatuses(settings []byte) []string {
	if len(settings) == 0 {
		return nil
	}
	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(settings, &parsed); err != nil {
		return nil
	}
	raw, ok := parsed[BarrierClosingStatusesKey]
	if !ok {
		return nil
	}
	var keys []string
	if err := json.Unmarshal(raw, &keys); err != nil {
		return nil
	}
	return keys
}

// StatusClosesBarrier mirrors the SQL function issue_status_closes_barrier:
// done/cancelled and statuses in the done/closed category close every barrier;
// workspace-configured keys additionally close stage barriers (via == "stage").
// Manual blocked_by edges keep the baseline rule.
func StatusClosesBarrier(settings []byte, status, category, via string) bool {
	if status == Done || status == Cancelled || category == CategoryDone || category == CategoryClosed {
		return true
	}
	if via != "stage" {
		return false
	}
	return slices.Contains(BarrierClosingStatuses(settings), status)
}
