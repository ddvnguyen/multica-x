package daemon

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/multica-ai/multica/server/pkg/agent"
)

func newStepTelemetryTestDaemon(t *testing.T) *Daemon {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return &Daemon{
		client: NewClient(srv.URL),
		logger: slog.Default(),
	}
}

// TestStepTelemetryPostStopSend: firing observe after stop() returns must not
// panic (M-1170). Run with -count=40 -race.
func TestStepTelemetryPostStopSend(t *testing.T) {
	d := newStepTelemetryTestDaemon(t)
	observe, stop := d.startStepTelemetry("task-1", slog.Default())
	stop()
	// idempotent
	stop()
	// late send is dropped, no panic
	observe(agent.StepTelemetry{})
}

// TestStepTelemetryConcurrentObserveStop: concurrent observe vs stop must not
// race or panic (M-1170). Run with -count=40 -race.
func TestStepTelemetryConcurrentObserveStop(t *testing.T) {
	d := newStepTelemetryTestDaemon(t)
	observe, stop := d.startStepTelemetry("task-1", slog.Default())

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				observe(agent.StepTelemetry{})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		stop()
	}()
	wg.Wait()
}
