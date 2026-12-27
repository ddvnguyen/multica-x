package service

import (
	"encoding/json"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// hasTaskCheckinMMX reports the task-level `checkin` stamp that any run can
// write with `multica issue checkin`, beside upstream's wakeup-only check-in.
func hasTaskCheckinMMX(task db.AgentTaskQueue) bool {
	var ctx struct {
		Checkin json.RawMessage `json:"checkin"`
	}
	return json.Unmarshal(task.Context, &ctx) == nil && len(ctx.Checkin) > 0 && string(ctx.Checkin) != "null"
}
