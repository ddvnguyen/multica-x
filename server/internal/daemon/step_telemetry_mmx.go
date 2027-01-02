package daemon

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/multica-ai/multica/server/pkg/agent"
)

// M-774/M-1170: step-level telemetry sink. Fork-owned (moved out of
// daemon.go to keep the upstream diff small). Buffers telemetry in a channel
// and drains it in a dedicated goroutine with a per-request context so the
// final events survive run cancellation. Late sends after stop() returns are
// dropped instead of panicking on a closed channel.

// startStepTelemetry wires the sink into a task and returns an observe
// callback (handed to the backend via ExecOptions.OnStepTelemetry) and a stop
// func that drains and closes. stop is idempotent via sync.OnceFunc.
func (d *Daemon) startStepTelemetry(taskID string, taskLog *slog.Logger) (observe func(agent.StepTelemetry), stop func()) {
	telemetryCh := make(chan StepTelemetryData, 64)
	telemetryDone := make(chan struct{})
	stepTelemetryUnsupported := false

	mu := &sync.Mutex{}
	closed := false

	go func() {
		defer close(telemetryDone)
		for data := range telemetryCh {
			if stepTelemetryUnsupported {
				continue
			}
			reqCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := d.client.ReportStepTelemetry(reqCtx, taskID, data); err != nil {
				if isStepTelemetryUnsupported(err) {
					stepTelemetryUnsupported = true
					taskLog.Debug("step telemetry unsupported by server, skipping further posts")
				} else {
					taskLog.Debug("step telemetry report failed", "error", err)
				}
			}
			cancel()
		}
	}()

	observe = func(telemetry agent.StepTelemetry) {
		// Construct the payload first, then take the lock once.
		data := StepTelemetryData{
			StepIndex:     telemetry.StepIndex,
			EventKind:     telemetry.EventKind,
			Model:         telemetry.Model,
			InputTokens:   telemetry.Usage.InputTokens,
			OutputTokens:  telemetry.Usage.OutputTokens,
			CacheRead:     telemetry.Usage.CacheReadTokens,
			CacheWrite:    telemetry.Usage.CacheWriteTokens,
			DurationMs:    telemetry.DurationMs,
			ContextTokens: telemetry.ContextTokens,
			Metadata:      telemetry.Metadata,
		}
		mu.Lock()
		defer mu.Unlock()
		if closed {
			// Late telemetry after stop(): drop it.
			return
		}
		select {
		case telemetryCh <- data:
		default:
			// Channel full: drop this telemetry event (best-effort).
		}
	}

	stop = sync.OnceFunc(func() {
		mu.Lock()
		closed = true
		close(telemetryCh)
		mu.Unlock()
		<-telemetryDone
	})
	return observe, stop
}
