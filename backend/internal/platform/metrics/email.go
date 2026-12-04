package metrics

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

// Email records email sending attempts (ADR 0017).
type Email struct {
	attempts *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewEmail registers email metrics on reg, including gauges that query
// email_messages at scrape time.
func NewEmail(reg prometheus.Registerer, pool *pgxpool.Pool) *Email {
	e := &Email{
		attempts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "fincore_email_messages_total",
			Help: "Email sending attempts, by result: sent, retry (will be tried again) or failed (given up or refused).",
		}, []string{"result"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "fincore_email_attempt_duration_seconds",
			Help:    "Time one SMTP conversation took.",
			Buckets: []float64{.01, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}),
	}
	for _, r := range []string{"sent", "retry", "failed"} {
		e.attempts.WithLabelValues(r)
	}
	reg.MustRegister(e.attempts, e.duration, &emailBacklog{pool: pool})
	return e
}

// Observe matches email.Sender.Observe.
func (e *Email) Observe(result string, d time.Duration) {
	e.attempts.WithLabelValues(result).Inc()
	e.duration.Observe(d.Seconds())
}

var (
	emPendingDesc = prometheus.NewDesc("fincore_email_pending_messages",
		"Emails not yet sent or given up (including those waiting for a retry).", nil, nil)
	emOverdueDesc = prometheus.NewDesc("fincore_email_overdue_messages",
		"Emails due more than 2 minutes ago and not yet attempted: the senders are stuck or too slow.", nil, nil)
	emScrapeErrDesc = prometheus.NewDesc("fincore_email_backlog_scrape_error",
		"1 if the email backlog query failed during this scrape.", nil, nil)
)

type emailBacklog struct{ pool *pgxpool.Pool }

func (b *emailBacklog) Describe(ch chan<- *prometheus.Desc) {
	ch <- emPendingDesc
	ch <- emOverdueDesc
	ch <- emScrapeErrDesc
}

func (b *emailBacklog) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var pending, overdue int64
	err := b.pool.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE next_attempt_at < now() - $1::interval)
		FROM email_messages WHERE status = 'pending'`,
		fmtInterval(OverdueAfter)).Scan(&pending, &overdue)
	if err != nil {
		ch <- prometheus.MustNewConstMetric(emScrapeErrDesc, prometheus.GaugeValue, 1)
		return
	}
	ch <- prometheus.MustNewConstMetric(emScrapeErrDesc, prometheus.GaugeValue, 0)
	ch <- prometheus.MustNewConstMetric(emPendingDesc, prometheus.GaugeValue, float64(pending))
	ch <- prometheus.MustNewConstMetric(emOverdueDesc, prometheus.GaugeValue, float64(overdue))
}
