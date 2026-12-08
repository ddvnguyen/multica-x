package metrics

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// The report-issue tracer stores triage state in the feedback table (M-788
// S1), not in a counter, so the "untriaged" board asks the database at scrape
// time instead of a scheduler. One bounded aggregate per scrape keeps the
// dashboard honest after a report is triaged by hand.
//
// Status values are a CHECK-constrained enum (new / triaged / dismissed), so
// the query is an index-eligible equality scan over a table that holds support
// reports, not production traffic.
const feedbackTriageStateSQL = `
SELECT COUNT(*),
       COALESCE(EXTRACT(EPOCH FROM (now() - MIN(created_at))), 0)::float8
FROM feedback
WHERE status = 'new'`

// FeedbackTriageStateQuerier reads the persisted triage queue. Split from the
// collector so the scrape path is testable without a database.
type FeedbackTriageStateQuerier interface {
	FeedbackTriageState(ctx context.Context) (untriaged int64, oldestSeconds float64, err error)
}

type pgFeedbackTriageStateQuerier struct {
	pool *pgxpool.Pool
}

// NewPostgresFeedbackTriageStateQuerier returns the production querier.
func NewPostgresFeedbackTriageStateQuerier(pool *pgxpool.Pool) FeedbackTriageStateQuerier {
	return &pgFeedbackTriageStateQuerier{pool: pool}
}

func (q *pgFeedbackTriageStateQuerier) FeedbackTriageState(ctx context.Context) (int64, float64, error) {
	var untriaged int64
	var oldestSeconds float64
	if err := q.pool.QueryRow(ctx, feedbackTriageStateSQL).Scan(&untriaged, &oldestSeconds); err != nil {
		return 0, 0, err
	}
	return untriaged, oldestSeconds, nil
}

// FeedbackStateCollector exposes the feedback triage queue as two gauges:
//
//	multica_feedback_untriaged                reports still in status "new"
//	multica_feedback_oldest_untriaged_seconds age of the oldest one; 0 when empty
//
// A failed read emits no sample rather than a stale or zero value: an absent
// series is visible in Grafana as a gap, while 0 would read as "queue empty".
type FeedbackStateCollector struct {
	query   FeedbackTriageStateQuerier
	timeout time.Duration

	untriaged       *prometheus.Desc
	oldestUntriaged *prometheus.Desc
}

// feedbackStateTimeout bounds one scrape's aggregate so a slow primary cannot
// stretch a Prometheus scrape past its own timeout.
const feedbackStateTimeout = 3 * time.Second

func NewFeedbackStateCollector(query FeedbackTriageStateQuerier) *FeedbackStateCollector {
	return &FeedbackStateCollector{
		query:   query,
		timeout: feedbackStateTimeout,
		untriaged: prometheus.NewDesc(
			"multica_feedback_untriaged",
			"Feedback reports still in the new (untriaged) state.",
			nil, nil,
		),
		oldestUntriaged: prometheus.NewDesc(
			"multica_feedback_oldest_untriaged_seconds",
			"Age in seconds of the oldest untriaged feedback report; 0 when the queue is empty.",
			nil, nil,
		),
	}
}

func (c *FeedbackStateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.untriaged
	ch <- c.oldestUntriaged
}

func (c *FeedbackStateCollector) Collect(ch chan<- prometheus.Metric) {
	if c == nil || c.query == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()

	untriaged, oldestSeconds, err := c.query.FeedbackTriageState(ctx)
	if err != nil {
		// One warn per failed scrape: the scrape interval (30s in the shipped
		// job) bounds the volume, and a silent gap would hide a broken board.
		slog.Warn("feedback triage state scrape failed", "error", err)
		return
	}
	ch <- prometheus.MustNewConstMetric(c.untriaged, prometheus.GaugeValue, float64(untriaged))
	ch <- prometheus.MustNewConstMetric(c.oldestUntriaged, prometheus.GaugeValue, oldestSeconds)
}
