package metrics

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Stream records publishing payment events to NATS (ADR 0018).
type Stream struct {
	attempts *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewStream registers stream metrics on reg, including gauges that query
// stream_messages at scrape time. connected reports the NATS connection.
func NewStream(reg prometheus.Registerer, pool *pgxpool.Pool, connected func() bool) *Stream {
	s := &Stream{
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "fincore_stream_publish_total",
			Help: "Attempts to publish a payment event to NATS, by result: published or retry.",
		}, []string{"result"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "fincore_stream_publish_duration_seconds",
			Help:    "Time one publish took, until the stream acknowledged it.",
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 5, 10},
		}),
	}
	for _, r := range []string{"published", "retry"} {
		s.attempts.WithLabelValues(r)
	}
	reg.MustRegister(s.attempts, s.duration, &streamBacklog{pool: pool},
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "fincore_stream_connected",
			Help: "1 if the worker is connected to NATS.",
		}, func() float64 {
			if connected() {
				return 1
			}
			return 0
		}))
	return s
}

// Observe matches stream.Publisher.Observe.
func (s *Stream) Observe(result string, d time.Duration) {
	s.attempts.WithLabelValues(result).Inc()
	s.duration.Observe(d.Seconds())
}

var (
	stPendingDesc = prometheus.NewDesc("fincore_stream_pending_messages",
		"Payment events not yet published to NATS (including those waiting for a retry).", nil, nil)
	stOldestDesc = prometheus.NewDesc("fincore_stream_oldest_pending_seconds",
		"Age of the oldest payment event not yet published; 0 when none is waiting.", nil, nil)
	stScrapeErrDesc = prometheus.NewDesc("fincore_stream_backlog_scrape_error",
		"1 if the stream backlog query failed during this scrape.", nil, nil)
)

type streamBacklog struct{ pool *pgxpool.Pool }

func (b *streamBacklog) Describe(ch chan<- *prometheus.Desc) {
	ch <- stPendingDesc
	ch <- stOldestDesc
	ch <- stScrapeErrDesc
}

func (b *streamBacklog) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var pending int64
	var oldest float64
	err := b.pool.QueryRow(ctx, `
		SELECT count(*), COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8
		FROM stream_messages WHERE status = 'pending'`).Scan(&pending, &oldest)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(stScrapeErrDesc, prometheus.GaugeValue, 1)
		return
	}
	ch <- prometheus.MustNewConstMetric(stScrapeErrDesc, prometheus.GaugeValue, 0)
	ch <- prometheus.MustNewConstMetric(stPendingDesc, prometheus.GaugeValue, float64(pending))
	ch <- prometheus.MustNewConstMetric(stOldestDesc, prometheus.GaugeValue, oldest)
}
