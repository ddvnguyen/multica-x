package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/multica-ai/multica/server/internal/handler"
)

const agentAccessSweepInterval = 5 * time.Minute

func runAgentAccessSweeper(ctx context.Context, h *handler.Handler) {
	ticker := time.NewTicker(agentAccessSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, time.Minute)
			n := handler.SweepExpiredAgentAccessGrants(sweepCtx, h)
			if n > 0 {
				slog.Debug("agent access sweep revoked expired grants", "count", n)
			}
			cancel()
		}
	}
}
