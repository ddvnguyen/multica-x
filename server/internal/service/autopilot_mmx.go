package service

import (
	"context"
	"log/slog"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// mmAutopilotTickSourceKey carries the dispatch source ("schedule", "manual",
// "webhook") on the admission context. The upstream shouldSkipDispatch
// signature must not grow an MMX-only parameter, so the fork check reads the
// source from ctx instead; the admission call sites wrap ctx once.
type mmAutopilotTickSourceKey struct{}

// withAutopilotTickSource records the dispatch source for fork admission
// checks. Upstream code never reads it.
func withAutopilotTickSource(ctx context.Context, source string) context.Context {
	return context.WithValue(ctx, mmAutopilotTickSourceKey{}, source)
}

// mmScheduledTickQueuedBlocked reports whether this dispatch is a scheduled tick of
// a run_only autopilot whose work is still queued behind an unclaimed task
// (M-1194): at most one tick waits, later ticks are skipped. The hook in
// shouldSkipDispatch calls this; manual and webhook dispatches keep their
// upstream behaviour (a running task never blocks the next tick).
//
// On a failed lookup it logs and returns false — fail-open, so a transient
// database hiccup never silently swallows a scheduled tick.
func (s *AutopilotService) mmScheduledTickQueuedBlocked(ctx context.Context, ap db.Autopilot) bool {
	if source, _ := ctx.Value(mmAutopilotTickSourceKey{}).(string); source != "schedule" {
		return false
	}
	if ap.ExecutionMode != "run_only" {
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
