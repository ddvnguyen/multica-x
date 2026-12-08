package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/storage"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// M-789 S2: report-screenshot retention. The PNG dies on purge_after
// (created+60d, or triaged_at+3d once the linked card leaves triage); the
// text row lives on. Daily tick: screenshots are small and expiry is coarse,
// so hourly precision buys nothing. Each round is bounded (100 rows); a slow
// round finishes before the next tick because 100 object deletes are seconds,
// not hours. Overlapped rounds are impossible — one goroutine, one ticker.
const feedbackScreenshotSweepInterval = 24 * time.Hour

// feedbackScreenshotSweepBatch bounds one round's deletes.
const feedbackScreenshotSweepBatch = 100

// runFeedbackScreenshotSweeper deletes retention-expired report PNGs from the
// configured object store (S3 or local) and nulls their paths. A nil store
// skips the round: nothing was ever uploaded, so nothing can expire.
func runFeedbackScreenshotSweeper(ctx context.Context, queries *db.Queries, store storage.Storage) {
	ticker := time.NewTicker(feedbackScreenshotSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if store == nil {
				continue
			}
			sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
			if n, err := handler.SweepFeedbackScreenshots(sweepCtx, queries, store, feedbackScreenshotSweepBatch); err != nil {
				slog.Warn("feedback screenshot sweep failed", "error", err)
			} else if n > 0 {
				slog.Info("feedback screenshot sweep deleted", "count", n)
			}
			cancel()
		}
	}
}
