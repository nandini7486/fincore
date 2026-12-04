package metrics

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Webhooks records webhook delivery attempts (ADR 0016).
type Webhooks struct {
	attempts *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewWebhooks registers webhook metrics on reg, including gauges that query
// webhook_deliveries at scrape time.
func NewWebhooks(reg prometheus.Registerer, pool *pgxpool.Pool) *Webhooks {
	w := &Webhooks{
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "fincore_webhook_deliveries_total",
			Help: "Webhook delivery attempts, by result: delivered, retry (will be tried again) or failed (given up).",
		}, []string{"result"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "fincore_webhook_attempt_duration_seconds",
			Help:    "Time one delivery attempt took, including the receiver's answer.",
			Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}),
	}
	for _, r := range []string{"delivered", "retry", "failed"} {
		w.attempts.WithLabelValues(r) // export zeros, so rate() works from the start
	}
	reg.MustRegister(w.attempts, w.duration, &webhookBacklog{pool: pool})
	return w
}

// Observe matches webhooks.Sender.Observe.
func (w *Webhooks) Observe(result string, d time.Duration) {
	w.attempts.WithLabelValues(result).Inc()
	w.duration.Observe(d.Seconds())
}

// OverdueAfter: a delivery due longer than this and not yet attempted means
// the senders are not keeping up (or not running). Receivers that fail do
// not make deliveries overdue: a failed attempt reschedules them.
const OverdueAfter = 2 * time.Minute

var (
	whPendingDesc = prometheus.NewDesc("fincore_webhook_pending_deliveries",
		"Deliveries not yet delivered or given up (including those waiting for a retry).", nil, nil)
	whOverdueDesc = prometheus.NewDesc("fincore_webhook_overdue_deliveries",
		"Deliveries due more than 2 minutes ago and not yet attempted: the senders are stuck or too slow.", nil, nil)
	whScrapeErrDesc = prometheus.NewDesc("fincore_webhook_backlog_scrape_error",
		"1 if the webhook backlog query failed during this scrape.", nil, nil)
)

type webhookBacklog struct{ pool *pgxpool.Pool }

func (b *webhookBacklog) Describe(ch chan<- *prometheus.Desc) {
	ch <- whPendingDesc
	ch <- whOverdueDesc
	ch <- whScrapeErrDesc
}

func (b *webhookBacklog) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var pending, overdue int64
	err := b.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE next_attempt_at < now() - $1::interval)
		FROM webhook_deliveries WHERE status = 'pending'`,
		fmtInterval(OverdueAfter)).Scan(&pending, &overdue)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(whScrapeErrDesc, prometheus.GaugeValue, 1)
		return
	}
	ch <- prometheus.MustNewConstMetric(whScrapeErrDesc, prometheus.GaugeValue, 0)
	ch <- prometheus.MustNewConstMetric(whPendingDesc, prometheus.GaugeValue, float64(pending))
	ch <- prometheus.MustNewConstMetric(whOverdueDesc, prometheus.GaugeValue, float64(overdue))
}

func fmtInterval(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) + " seconds" }
