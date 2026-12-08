package metrics_test

import (
	"context"
	"errors"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/multica-ai/multica/server/internal/metrics"
)

type fakeFeedbackTriageQuerier struct {
	untriaged int64
	oldest    float64
	err       error
}

func (f fakeFeedbackTriageQuerier) FeedbackTriageState(context.Context) (int64, float64, error) {
	return f.untriaged, f.oldest, f.err
}

// gatherFeedbackGauges returns each collected family's single gauge value.
func gatherFeedbackGauges(t *testing.T, query metrics.FeedbackTriageStateQuerier) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(metrics.NewFeedbackStateCollector(query))

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	gauges := make(map[string]float64, len(families))
	for _, family := range families {
		if len(family.GetMetric()) != 1 {
			t.Fatalf("%s: got %d samples, want 1", family.GetName(), len(family.GetMetric()))
		}
		gauges[family.GetName()] = family.GetMetric()[0].GetGauge().GetValue()
	}
	return gauges
}

func TestFeedbackStateCollectorExposesQueueState(t *testing.T) {
	t.Parallel()

	gauges := gatherFeedbackGauges(t, fakeFeedbackTriageQuerier{untriaged: 7, oldest: 3600})

	got, ok := gauges["multica_feedback_untriaged"]
	if !ok {
		t.Fatal("multica_feedback_untriaged not collected")
	}
	if got != 7 {
		t.Fatalf("untriaged = %v, want 7", got)
	}

	got, ok = gauges["multica_feedback_oldest_untriaged_seconds"]
	if !ok {
		t.Fatal("multica_feedback_oldest_untriaged_seconds not collected")
	}
	if got != 3600 {
		t.Fatalf("oldest untriaged = %v, want 3600", got)
	}
}

// A failed read must leave a gap, not a zero: zero reads as "queue empty" on
// the board, which is the one answer a broken query must never give.
func TestFeedbackStateCollectorEmitsNothingOnError(t *testing.T) {
	t.Parallel()

	gauges := gatherFeedbackGauges(t, fakeFeedbackTriageQuerier{err: errors.New("primary unavailable")})
	if len(gauges) != 0 {
		t.Fatalf("collected %d families on error, want 0: %v", len(gauges), gauges)
	}
}
