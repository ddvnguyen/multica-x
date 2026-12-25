package service

import (
	"context"
	"log/slog"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// scheduledTickQueuedBlocked reports whether this dispatch is a scheduled tick
// of a run_only autopilot whose work is still queued behind an unclaimed task.
//
// Only scheduled ticks are covered: a manual "run now" or a webhook dispatch
// keeps its current behaviour (a running task never blocks the next tick).
//
// On a failed lookup it logs and returns false — fail-open, so a transient
// database hiccup never silently swallows a scheduled tick.
func (s *AutopilotService) scheduledTickQueuedBlocked(ctx context.Context, ap db.Autopilot, source string) bool {
	if source != "schedule" || ap.ExecutionMode != "run_only" {
		return false
	}
	blocked, err := s.Queries.HasQueuedTaskForEarlierAutopilotRun(ctx, ap.ID)
	if err != nil {
		slog.Warn("autopilot admission: failed to check for queued earlier run",
			"autopilot_id", util.UUIDToString(ap.ID),
			"error", err,
		)
		return false
	}
	return blocked
}
