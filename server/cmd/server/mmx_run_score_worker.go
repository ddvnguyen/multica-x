package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/dshsession"
	"github.com/multica-ai/multica/server/pkg/featureflag"
)

// mmxRunScoreTickInterval is the 1-5 minute cadence from the M-1279 spec.
const mmxRunScoreTickInterval = 2 * time.Minute

// runMmxRunScoreWorker scores finished runs on a timer. Each tick checks the
// mmx_run_scoring flag, so the worker idles while it is off.
func runMmxRunScoreWorker(
	ctx context.Context,
	pool *pgxpool.Pool,
	flags *featureflag.Service,
	readDshEvents func(ctx context.Context, sessionID, workDir string) ([]dshsession.Event, error),
) {
	w := &service.MmxRunScoreWorker{Pool: pool, Flags: flags, ReadDshEvents: readDshEvents}
	runPeriodicSweep(ctx, mmxRunScoreTickInterval, func() {
		written, err := w.Tick(ctx)
		if err != nil {
			slog.Warn("mmx run score worker: tick failed", "error", err)
			return
		}
		if written > 0 {
			slog.Info("mmx run score worker: scored runs", "count", written)
		}
	})
}
