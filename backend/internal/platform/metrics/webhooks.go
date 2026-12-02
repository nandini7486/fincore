package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Webhooks records webhook delivery attempts (ADR 0016).
type Webhooks struct {
	attempts *prometheus.CounterVec
	duration prometheus.Histogram
}

// NewWebhooks registers webhook metrics on reg.
func NewWebhooks(reg prometheus.Registerer) *Webhooks {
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
	reg.MustRegister(w.attempts, w.duration)
	return w
}

// Observe matches webhooks.Sender.Observe.
func (w *Webhooks) Observe(result string, d time.Duration) {
	w.attempts.WithLabelValues(result).Inc()
	w.duration.Observe(d.Seconds())
}
